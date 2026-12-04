package panes

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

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

type overviewPaneState struct {
	loadedChildren bool
	loading        bool
	pullsRequested bool
	// pullsFailures and pullsRetryAt back off PR fetch retries after errors.
	pullsFailures int
	pullsRetryAt  time.Time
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
	newTodoText    string
	showNewTodo    bool
	todoInput      ui.Handle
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

func (m *Manager) renderOverview(c *ui.Context, st *state.AppState, threadID string, tab state.PaneTab, leafID string, _ bool) ui.Element {
	p := theme.Current(c)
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

	// Load the project's PRs once for local threads; the hub links each to its owning thread.
	// A failed fetch is retried on a later render, with backoff.
	if !os.pullsRequested && th != nil && th.ProjectID != "" && st.Backend != nil && !st.IsRemoteHost(resolveThreadHostID(st, threadID)) && !time.Now().Before(os.pullsRetryAt) {
		os.pullsRequested = true
		backend := st.Backend
		params := protocol.PRListParams{ProjectID: th.ProjectID}
		go func() {
			// Bounded so a hung gh still reaches the retry path below.
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			res, err := backend.ListPulls(ctx, params)
			cancel()
			m.postUI(st, func() {
				if err != nil {
					os.pullsFailures++
					os.pullsRetryAt = time.Now().Add(pullsRetryDelay(os.pullsFailures))
					os.pullsRequested = false
					return
				}
				os.pullsFailures = 0
				st.MergePulls(res.Pulls)
			})
		}()
	}

	root := ui.Column(c.Key("pane-overview-" + key)).
		Grow(1).
		Fill().
		Background(p.Panel)

	root.Children(func() {
		tk := novaStyle(p)
		// Quick actions toolbar
		paneToolbar(c, "ov-bar-"+key, func() {
			ui.Text(c, "Workspace Overview").FontSize(13).FontWeight(500).TextColor(p.Text).SingleLine()
			ui.Spacer(c)
			compactButton(c, "ov-act-files-"+key, "folder", "Files", false).OnClick(func() {
				st.OpenPaneTab(threadID, leafID, state.PaneTab{Kind: state.PaneFiles, Title: "Files", Closable: true})
			})
			compactButton(c, "ov-act-diffs-"+key, "doc.on.doc", "Diffs", false).OnClick(func() {
				st.OpenPaneTab(threadID, leafID, state.PaneTab{Kind: state.PaneDiffs, Title: "Diffs", Closable: true})
			})
			compactButton(c, "ov-act-shell-"+key, "terminal", "Shell", false).OnClick(func() {
				st.OpenPaneTab(threadID, leafID, state.PaneTab{Kind: state.PaneShell, Title: "Shell", Closable: true})
			})
			compactButton(c, "ov-act-preview-"+key, "globe", "Preview", false).OnClick(func() {
				st.OpenPaneTab(threadID, leafID, state.PaneTab{Kind: state.PaneServicePreview, Title: "Preview", Closable: true})
			})
			compactButton(c, "ov-act-setup-"+key, "wrench.and.screwdriver", "Setup", false).OnClick(func() {
				st.OpenPaneTab(threadID, leafID, state.PaneTab{Kind: state.PaneSetup, Title: "Setup", Closable: true})
			})
		})
		hairlineH(c, tk)

		ui.Scroll(c.Key("ov-scroll-" + key)).
			TrackScroll(scroll).
			Grow(1).
			FillWidth().
			Padding(12).
			Gap(14).
			Children(func() {
				// Thread summary header card
				if th != nil {
					renderOverviewSummaryCard(c, st, th, key)
				}

				// 1. Thread Todos (interactive check/uncheck/add/delete, persisted via thread.update)
				m.renderOverviewTodos(c, st, threadID, th, os, key)

				// 2. Subagents & Tasks Hierarchy Tree (nested up to depth 3)
				renderOverviewSubagents(c, st, threadID, leafID, os, key)

				// 3. Captain Crew (when Captain thread)
				if th != nil && (th.Kind == protocol.ThreadKindCaptain || th.CaptainMeta != nil) {
					renderOverviewCaptainCrew(c, st, threadID, leafID, th, os, key)
				}

				// 4. Linked Pull Requests
				renderOverviewLinkedPRs(c, st, threadID, leafID, th, os, key)

				// 5. Recent Drive Files & Volumes
				renderOverviewDriveSection(c, st, threadID, leafID, th, key)
			})
	})

	return root
}

func renderOverviewSummaryCard(c *ui.Context, st *state.AppState, th *protocol.Thread, key string) {
	p := theme.Current(c)
	tk := novaStyle(p)
	novaCard(c, "ov-summary-"+key, tk).
		Padding(12, 14).
		Gap(8).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
				title := th.Title
				if title == "" {
					title = "Untitled Thread"
				}
				ui.Text(c, title).FontSize(14).FontWeight(500).TextColor(p.Text).Grow(1).SingleLine()
				statusFG, statusBG := threadStatusColors(p, th.Status)
				theme.Pill(c, "", string(th.Status), statusFG, statusBG)
			})
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(6).Wrap().Children(func() {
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
					theme.Pill(c, hostIcon, st.HostDisplayName(hostID), tk.Muted1, tk.Secondary)
				}
				if th.Branch != "" {
					theme.Pill(c, "arrow.triangle.branch", th.Branch, tk.Muted1, tk.Secondary)
				}
				if th.ModelID != "" {
					theme.Pill(c, "sparkles", th.ModelID, tk.Muted1, tk.Secondary)
				}
				if th.DiffStat != nil && (th.DiffStat.FilesChanged > 0 || th.DiffStat.Additions > 0 || th.DiffStat.Deletions > 0) {
					ui.Row(c).AlignItems(ui.Center).Gap(4).Padding(3, 8).Radius(theme.PillRadius).Background(tk.Secondary).Children(func() {
						theme.Icon(c, "doc.on.doc", 11, tk.Muted2)
						ui.Text(c, fmt.Sprintf("%d files", th.DiffStat.FilesChanged)).FontSize(11.5).TextColor(tk.Muted1).SingleLine()
						ui.Text(c, fmt.Sprintf("+%d", th.DiffStat.Additions)).Font("monospace").FontSize(11.5).FontWeight(500).TextColor(tk.DiffAdd).SingleLine()
						ui.Text(c, fmt.Sprintf("-%d", th.DiffStat.Deletions)).Font("monospace").FontSize(11.5).FontWeight(500).TextColor(tk.DiffDel).SingleLine()
					})
				}
				if pr := projectForThread(st, th.ID); pr != nil {
					theme.Pill(c, "folder", pr.Name, tk.Muted1, tk.Secondary)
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

func (m *Manager) renderOverviewTodos(c *ui.Context, st *state.AppState, threadID string, th *protocol.Thread, os *overviewPaneState, key string) {
	p := theme.Current(c)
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

	tk := novaStyle(p)
	novaCard(c, "ov-todos-"+key, tk).
		Padding(4, 0, 8, 0).
		Children(func() {
			novaSectionHeader(c, "Todos", tk, func() {
				if len(todos) > 0 {
					theme.Badge(c, fmt.Sprintf("%d/%d", doneCount, len(todos)), tk.Muted2, tk.Secondary)
				}
				compactButton(c, "ov-add-todo-"+key, "plus", "Add", os.showNewTodo).OnClick(func() {
					os.showNewTodo = !os.showNewTodo
					if os.showNewTodo {
						os.todoInput.Focus(c)
					}
				})
			})

			if os.showNewTodo {
				ui.Row(c.Key("ov-todo-new-row-" + key)).
					FillWidth().
					Padding(4, 10).
					Gap(6).
					AlignItems(ui.Center).
					Children(func() {
						inp := ui.TextInput(c.Key("ov-todo-input-"+key), &os.newTodoText).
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
						compactButton(c, "ov-todo-save-"+key, "checkmark", "Save", true).OnClick(addFn)
					})
			}

			if len(todos) == 0 {
				ui.Row(c).Padding(4, 12).Children(func() {
					ui.Text(c, "No todos tracked for this thread yet.").FontSize(12).TextColor(p.TextMuted)
				})
				return
			}

			for i := range todos {
				idx := i
				td := todos[i]
				checked := td.Status == "completed"
				row := ui.Row(c.Key(fmt.Sprintf("ov-todo-%s-%d-%s", key, idx, td.ID))).
					FillWidth().
					Padding(4, 10).
					AlignItems(ui.Center).
					Gap(8)
				if row.Hovered() {
					row.Background(p.SurfaceHover)
				}
				row.Children(func() {
					cb := ui.Checkbox(c.Key(fmt.Sprintf("ov-todo-cb-%s-%d", key, idx)), &checked, "").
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
					ui.Text(c, td.Title).FontSize(12.5).TextColor(textColor).Grow(1)
					if td.Status == "in_progress" {
						theme.Badge(c, "active", p.Accent, p.AccentSoft)
					}
					delBtn := theme.IconButton(c.Key(fmt.Sprintf("ov-todo-del-%s-%d-%s", key, idx, td.ID)), "xmark", "Delete "+td.Title, false)
					delBtn.OnClick(func() {
						if th == nil || idx < 0 || idx >= len(th.Todos) {
							return
						}
						th.Todos = slices.Delete(th.Todos, idx, idx+1)
						m.persistThreadTodos(st, threadID, th.Todos)
					})
				})
			}
		})
}

func renderOverviewSubagents(c *ui.Context, st *state.AppState, threadID, leafID string, os *overviewPaneState, key string) {
	p := theme.Current(c)

	var crewIDs []string
	if th, ok := st.FindThread(threadID); ok && th.CaptainMeta != nil {
		crewIDs = th.CaptainMeta.CrewIDs
	}
	roots, childrenOf := overviewSubagents(threadID, crewIDs, os.crew, st.Threads, os.remoteChildren)

	tk := novaStyle(p)
	novaCard(c, "ov-subagents-"+key, tk).
		Padding(4, 0, 8, 0).
		Children(func() {
			novaSectionHeader(c, "Subagents & tasks", tk, func() {
				if len(roots) > 0 {
					theme.Badge(c, fmt.Sprintf("%d", len(roots)), tk.Muted2, tk.Secondary)
				}
			})
			if len(roots) == 0 {
				ui.Row(c).Padding(4, 12).Children(func() {
					ui.Text(c, "No nested subagents or side threads spawned.").FontSize(12).TextColor(p.TextMuted)
				})
				return
			}

			var walk func(items []protocol.Thread, depth int)
			walk = func(items []protocol.Thread, depth int) {
				if depth > 3 {
					return
				}
				for _, child := range items {
					ch := child
					indent := float32(10 + depth*16)
					row := ui.Row(c.Key(fmt.Sprintf("ov-sub-%s-%s", key, ch.ID))).
						FillWidth().
						Padding(5, 10, 5, indent).
						AlignItems(ui.Center).
						Gap(8)
					if row.Hovered() {
						row.Background(p.SurfaceHover)
					}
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
						theme.Icon(c, icon, 13, p.Accent)
						title := ch.Title
						if title == "" {
							title = ch.ID
						}
						ui.Text(c, title).FontSize(12.5).TextColor(p.Text).Grow(1).SingleLine()
						if st.IsRemoteHost(ch.HostID) {
							theme.Badge(c, st.HostDisplayName(ch.HostID), tk.Muted1, tk.Secondary)
						}
						fg, bg := threadStatusColors(p, ch.Status)
						theme.Badge(c, string(ch.Status), fg, bg)
					})
					if depth < 3 {
						if grand := childrenOf(ch.ID); len(grand) > 0 {
							walk(grand, depth+1)
						}
					}
				}
			}
			walk(roots, 0)
		})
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

func renderOverviewCaptainCrew(c *ui.Context, st *state.AppState, threadID, leafID string, th *protocol.Thread, os *overviewPaneState, key string) {
	p := theme.Current(c)
	var crewIDs []string
	if th.CaptainMeta != nil {
		crewIDs = th.CaptainMeta.CrewIDs
	}
	crew := mergeCaptainCrew(threadID, crewIDs, os.crew, st.Threads)
	tk := novaStyle(p)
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
	renderCrewErr := func() {
		ui.Row(c).FillWidth().Padding(4, 12).AlignItems(ui.Center).Gap(8).Children(func() {
			theme.Icon(c, "exclamationmark.triangle", 12, tk.Destructive)
			ui.Text(c, "Couldn't load crew: "+os.crewErr).FontSize(12).TextColor(tk.Destructive).Grow(1).SingleLine()
			compactButton(c, "ov-crew-retry-"+key, "arrow.clockwise", "Retry", false).OnClick(retry)
		})
	}
	renderCrewLoading := func() {
		ui.Row(c).Padding(4, 12).AlignItems(ui.Center).Gap(8).Children(func() {
			theme.Spinner(c, 12, p.TextMuted)
			ui.Text(c, "Loading crew…").FontSize(12).TextColor(p.TextMuted)
		})
	}

	novaCard(c, "ov-crew-"+key, tk).
		Padding(4, 0, 8, 0).
		Children(func() {
			novaSectionHeader(c, "Captain crew", tk, func() {
				if active > 0 {
					fg, bg := threadStatusColors(p, protocol.ThreadStatusWorking)
					theme.Badge(c, fmt.Sprintf("%d working", active), fg, bg)
				}
				if !pending {
					theme.Badge(c, fmt.Sprintf("%d", len(crew)), tk.Muted2, tk.Secondary)
				}
				compactButton(c, "ov-cap-issues-"+key, "circle.inset.filled", "Issues", false).OnClick(func() {
					st.OpenPaneTab(threadID, leafID, state.PaneTab{
						Kind:       state.PaneCaptainIssues,
						Title:      "Captain issues",
						ResourceID: threadID,
						Closable:   true,
					})
				})
			})
			// Errors are surfaced even when (possibly stale) rows exist.
			if os.crewErr != "" {
				renderCrewErr()
			}
			if len(crew) == 0 {
				switch {
				case pending:
					renderCrewLoading()
				case os.crewErr == "":
					ui.Row(c).Padding(4, 12).Children(func() {
						ui.Text(c, "No crew threads assigned to this Captain yet.").FontSize(12).TextColor(p.TextMuted)
					})
				}
				return
			}
			if pending {
				defer renderCrewLoading()
			}
			for _, member := range crew {
				mb := member
				title := mb.Title
				if title == "" {
					title = mb.ID
				}
				row := ui.Row(c.Key("ov-crew-row-" + key + "-" + mb.ID)).
					FillWidth().
					Padding(5, 10).
					AlignItems(ui.Center).
					Gap(8)
				if row.Hovered() {
					row.Background(p.SurfaceHover)
				}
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
						theme.Spinner(c, 13, p.Accent)
					} else {
						theme.Icon(c, "person.crop.circle", 13, p.Info)
					}
					ui.Text(c, title).FontSize(12.5).TextColor(p.Text).Grow(1).SingleLine()
					if st.IsRemoteHost(mb.HostID) {
						theme.Badge(c, st.HostDisplayName(mb.HostID), tk.Muted1, tk.Secondary)
					}
					fg, bg := threadStatusColors(p, mb.Status)
					theme.Badge(c, string(mb.Status), fg, bg)
				})
			}
		})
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

func renderOverviewLinkedPRs(c *ui.Context, st *state.AppState, threadID, leafID string, th *protocol.Thread, os *overviewPaneState, key string) {
	p := theme.Current(c)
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

	tk := novaStyle(p)
	renderRow := func(lp linkedPull) {
		item := lp.PR
		source := lp.Source
		row := ui.Row(c.Key("ov-pr-" + key + "-" + item.ID)).
			FillWidth().
			Padding(5, 12).
			AlignItems(ui.Center).
			Gap(8)
		if row.Hovered() {
			row.Background(tk.CardHover)
		}
		row.OnClick(func() {
			st.OpenPaneTab(threadID, leafID, state.PaneTab{
				Kind:       state.PanePR,
				Title:      fmt.Sprintf("PR #%d", item.Number),
				ResourceID: item.ID,
				Closable:   true,
			})
		})
		row.Children(func() {
			theme.Icon(c, "arrow.triangle.pull", 13, pullStateColor(p, item.State))
			ui.Text(c, fmt.Sprintf("#%d %s", item.Number, item.Title)).
				FontSize(12.5).TextColor(p.Text).Grow(1).SingleLine()
			if source != nil {
				ui.Text(c, crewLabel(source)).FontSize(11.5).TextColor(tk.Muted2).SingleLine().MaxWidth(160)
			}
			ui.Row(c).AlignItems(ui.Center).Gap(4).Children(func() {
				ui.Text(c, fmt.Sprintf("+%d", item.Additions)).Font("monospace").FontSize(11.5).FontWeight(500).TextColor(tk.DiffAdd).SingleLine()
				ui.Text(c, fmt.Sprintf("-%d", item.Deletions)).Font("monospace").FontSize(11.5).FontWeight(500).TextColor(tk.DiffDel).SingleLine()
			})
			theme.Badge(c, string(item.State), pullStateColor(p, item.State), pullStateBg(p, item.State))
		})
	}

	novaCard(c, "ov-prs-"+key, tk).
		Padding(4, 0, 8, 0).
		Children(func() {
			// The badge counts open/draft PRs only; merged/closed are counted on the toggle row.
			novaSectionHeader(c, "Linked pull requests", tk, func() {
				if len(open) > 0 {
					theme.Badge(c, fmt.Sprintf("%d", len(open)), tk.Muted2, tk.Secondary)
				}
			})
			if len(linked) == 0 {
				ui.Row(c).Padding(4, 12).Children(func() {
					ui.Text(c, "No pull requests linked to this branch.").FontSize(12).TextColor(tk.Muted2)
				})
				return
			}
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
			toggle := ui.Row(c.Key("ov-pr-toggle-"+key)).
				FillWidth().
				Padding(5, 12).
				AlignItems(ui.Center).
				Gap(6)
			if toggle.Hovered() {
				toggle.Background(tk.CardHover)
			}
			toggle.OnClick(func() { os.showClosedPRs = !os.showClosedPRs })
			toggle.Children(func() {
				theme.Icon(c, icon, 11, tk.Muted2)
				ui.Text(c, label).FontSize(12).TextColor(tk.Muted2).SingleLine()
			})
			if os.showClosedPRs {
				for _, lp := range closed {
					renderRow(lp)
				}
			}
		})
}

func renderOverviewDriveSection(c *ui.Context, st *state.AppState, threadID, leafID string, th *protocol.Thread, key string) {
	p := theme.Current(c)
	tk := novaStyle(p)
	var vols []protocol.DriveVolume
	for _, v := range st.DriveVolumes {
		if v.ScopeID == threadID || (th != nil && th.ProjectID != "" && v.ScopeID == th.ProjectID) || v.Scope == protocol.DriveScopeUser {
			vols = append(vols, v)
		}
	}

	novaCard(c, "ov-drive-"+key, tk).
		Padding(4, 0, 8, 0).
		Children(func() {
			novaSectionHeader(c, "Recent Drive volumes", tk, func() {
				if len(vols) > 0 {
					theme.Badge(c, fmt.Sprintf("%d", len(vols)), tk.Muted2, tk.Secondary)
				}
			})
			if len(vols) == 0 {
				ui.Row(c).Padding(4, 12).Children(func() {
					ui.Text(c, "No Drive volumes attached.").FontSize(12).TextColor(tk.Muted2)
				})
				return
			}
			for _, vol := range vols {
				v := vol
				row := ui.Row(c.Key("ov-drv-" + key + "-" + v.ID)).
					FillWidth().
					Padding(5, 12).
					AlignItems(ui.Center).
					Gap(8)
				if row.Hovered() {
					row.Background(tk.CardHover)
				}
				row.OnClick(func() {
					st.OpenPaneTab(threadID, leafID, state.PaneTab{
						Kind:       state.PaneFiles,
						Title:      "Files",
						ResourceID: v.ID,
						Closable:   true,
					})
				})
				row.Children(func() {
					theme.Icon(c, "externaldrive", 13, tk.Muted2)
					ui.Text(c, v.Name).FontSize(12.5).TextColor(p.Text).Grow(1).SingleLine()
					theme.Badge(c, fmt.Sprintf("v%d · %d files", v.CurrentVersion, v.FileCount), tk.Muted2, tk.Secondary)
				})
			}
		})
}

func threadStatusColors(p theme.Palette, s protocol.ThreadStatus) (fg, bg ui.Color) {
	tk := novaStyle(p)
	switch s {
	case protocol.ThreadStatusWorking:
		return tk.PrimaryInk, p.AccentSoft
	case protocol.ThreadStatusWaiting:
		return tk.WarningFg, p.WarningSoft
	case protocol.ThreadStatusError:
		return tk.Destructive, p.DangerSoft
	default:
		return tk.Muted2, tk.Secondary
	}
}

func pullStateColor(p theme.Palette, s protocol.PullState) ui.Color {
	tk := novaStyle(p)
	switch s {
	case protocol.PullStateOpen:
		return tk.Success
	case protocol.PullStateMerged:
		return tk.Complete
	case protocol.PullStateClosed:
		return tk.Destructive
	default:
		return tk.Muted2
	}
}

func pullStateBg(p theme.Palette, s protocol.PullState) ui.Color {
	tk := novaStyle(p)
	switch s {
	case protocol.PullStateOpen:
		return p.SuccessSoft
	case protocol.PullStateMerged:
		return tk.Complete.Alpha(0.14)
	case protocol.PullStateClosed:
		return p.DangerSoft
	default:
		return tk.Secondary
	}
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
