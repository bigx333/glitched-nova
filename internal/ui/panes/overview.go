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

type overviewPaneState struct {
	loadedChildren bool
	loading        bool
	// showClosedPRs expands merged/closed rows in the Linked pull requests card.
	showClosedPRs  *ui.Signal[bool]
	remoteChildren []protocol.Thread
	// syncedSeq is the st.ThreadsSeq the side fetches below were taken at;
	// a newer seq means some thread changed and children/crew are refetched.
	syncedSeq uint64
	// crew is the Captain roster from captain.crew.list. It includes
	// kind=subagent crew, which the desktop thread list never carries.
	crew         []protocol.Thread
	crewLoaded   bool
	crewErr      string
	crewRev      *ui.Signal[uint64]
	pullsUIRrev  *ui.Signal[uint64]
	pullsPollRev *ui.Signal[uint64]
	newTodoText  *ui.Signal[string]
	showNewTodo  *ui.Signal[bool]
	todoInput    ui.Element
}

func (m *Manager) overviewStateFor(key string) *overviewPaneState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.overviews[key]; ok {
		return s
	}
	s := &overviewPaneState{
		showClosedPRs: ui.NewSignal(false),
		crewRev:       ui.NewSignal(uint64(0)),
		pullsUIRrev:   ui.NewSignal(uint64(0)),
		pullsPollRev:  ui.NewSignal(uint64(0)),
		newTodoText:   ui.NewSignal(""),
		showNewTodo:   ui.NewSignal(false),
	}
	m.overviews[key] = s
	return s
}

func (m *Manager) renderOverview(st *state.AppState, threadID string, tab state.PaneTab, leafID string, _ bool) ui.Element {
	c := ui.Current()
	key := paneKey(threadID, tab.ID)
	os := m.overviewStateFor(key)

	// Fetch subagent children (and Captain crew) on open, then again whenever
	// the hub reports a thread change, so crew status stays live.
	type crewWatchKey struct {
		threadsRev uint64
		dataRev    uint64
		crewRev    uint64
		threadsSeq uint64
	}
	ui.Watch(func() crewWatchKey {
		return crewWatchKey{
			threadsRev: st.Track(state.DomainThreads),
			dataRev:    st.Track(state.DomainData),
			crewRev:    os.crewRev.Get(),
			threadsSeq: st.ThreadsSeq,
		}
	}, func(_, _ crewWatchKey) {
		th, _ := st.FindThread(threadID)
		isCaptain := th != nil && (th.Kind == protocol.ThreadKindCaptain || th.CaptainMeta != nil)
		if !os.loading && st.Backend != nil && (!os.loadedChildren || os.syncedSeq != st.ThreadsSeq || (isCaptain && !os.crewLoaded && os.crewErr == "")) {
			os.loading = true
			backend := st.Backend
			seq := st.ThreadsSeq
			// The shared roster (kept fresh by the backend's roster sync) makes
			// the pane's own crew fetch redundant.
			_, sharedRoster := st.CaptainRosters[threadID]
			fetchCrew := isCaptain && !sharedRoster
			go func() {
				// Separate deadlines so a slow children call can't starve the crew call.
				ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
				var res protocol.ThreadChildrenResult
				err := backend.Call(ctx, protocol.MethodThreadChildren, protocol.IDParams{ID: threadID}, &res)
				cancel()
				var crewRes protocol.ThreadListResult
				var crewErr error
				if fetchCrew {
					crewCtx, crewCancel := context.WithTimeout(context.Background(), 15*time.Second)
					crewErr = backend.Call(crewCtx, protocol.MethodCaptainCrewList, protocol.IDParams{ID: threadID}, &crewRes)
					crewCancel()
				}
				m.postUICtx(c, st, func() {
					os.loading = false
					os.loadedChildren = true
					os.syncedSeq = seq
					if err == nil {
						os.remoteChildren = res.Children
					}
					switch {
					case isCaptain && !fetchCrew:
						os.crewLoaded = true
						os.crewErr = ""
					case isCaptain:
						if crewErr != nil {
							os.crewErr = crewErr.Error()
						} else {
							os.crew = crewRes.Threads
							os.crewErr = ""
							os.crewLoaded = true
						}
					}
					os.crewRev.Set(os.crewRev.Peek() + 1)
				})
			}()
		}
	})

	scroll := m.scrollFor(key)
	root := ui.Column().Key("pane-overview-"+key).
		Style(style.Grow(1), style.Width(style.Fill), style.Height(style.Fill))

	// The flag lives on this mounted overview root, so it starts over each time
	// the pane is shown again (tab re-selected, thread switched back to).
	shown := false
	var cancelPullsTimer func()
	ui.OnCleanup(func() {
		if cancelPullsTimer != nil {
			cancelPullsTimer()
			cancelPullsTimer = nil
		}
	})

	type pullsPollKey struct {
		winActive bool
		pollRev   uint64
		dataRev   uint64
		threadRev uint64
		connRev   uint64
	}
	ui.Watch(func() pullsPollKey {
		return pullsPollKey{
			winActive: c.WindowActive().Get(),
			pollRev:   os.pullsPollRev.Get(),
			dataRev:   st.Track(state.DomainData),
			threadRev: st.Track(state.DomainThreads),
			connRev:   st.Track(state.DomainConnection),
		}
	}, func(_, _ pullsPollKey) {
		if cancelPullsTimer != nil {
			cancelPullsTimer()
			cancelPullsTimer = nil
		}
		th, _ := st.FindThread(threadID)
		if m.pollOverviewPulls(c, st, os, threadID, th, !shown, c.WindowActive().Peek(), func(d time.Duration) {
			cancelPullsTimer = c.After(d, func() {
				os.pullsPollRev.Set(os.pullsPollRev.Peek() + 1)
			})
		}) {
			shown = true
		}
	})

	open := func(kind state.PaneKind, title string) func() {
		return func() {
			st.OpenPaneTab(threadID, leafID, state.PaneTab{Kind: kind, Title: title, Closable: true})
		}
	}
	root.Children(func() {
		bar := paneToolbarRow("ov-bar-" + key)
		barSize := bar.Size()
		inline := overviewInlineActions(barSize)
		bar.Children(func() {
			ui.Show(func() bool { w := barSize.Get().Width; return w <= 0 || w >= 96 }, func() {
				ui.Dynamic(func() {
					st.Track(state.DomainThreads, state.DomainData, state.DomainTheme)
					name := "Workspace Overview"
					if proj := projectForThread(st, threadID); proj != nil {
						name = proj.Name
					}
					theme.Icon("cube", theme.IconControl, theme.Current().AccentInk)
					theme.Label(theme.BodyStrong, name, style.Color{}).Style(style.Shrink(1), style.MinWidth(0), style.SingleLine(true)).Tooltip(name)
				})
			})
			ui.Spacer()
			ui.DynamicOn(inline.Get, func(n int) {
				for _, a := range overviewActions[:n] {
					paneIconButton("ov-act-"+a.id+"-"+key, a.icon, a.title, false).OnClick(open(a.kind, a.title))
				}
				if n == len(overviewActions) {
					return
				}
				paneIconButton("ov-act-more-"+key, "ellipsis", "More panes", false).PopoverMenuButton(func(menu *ui.Menu) {
					for _, a := range overviewActions[n:] {
						menu.Item(a.title).OnClick(open(a.kind, a.title))
					}
				}, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Side: ui.SideBottom, Align: style.End}})
			})
		})
		theme.Divider()

		ui.ScrollView().Key("ov-scroll-"+key).
			TrackScroll(scroll).
			Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space12, theme.Space8), style.Gap(theme.Space12)).
			Children(func() {
				ui.Dynamic(func() {
					_ = st.Track(state.DomainThreads, state.DomainData)
					th, _ := st.FindThread(threadID)
					if th != nil {
						renderOverviewSummaryCard(st, th, key)
						theme.Divider()
					}
				})
				m.renderOverviewTodos(st, threadID, os, key)
				theme.Divider()
				ui.Dynamic(func() {
					st.Track(state.DomainThreads, state.DomainData, state.DomainTheme)
					var linked []protocol.Issue
					for _, issue := range st.Issues {
						if issue.ArchivedAt == nil && (issue.CaptainID == threadID || slices.Contains(issue.LinkedThreadIDs, threadID)) {
							linked = append(linked, issue)
						}
					}
					overviewSection("ov-issues-"+key, theme.SectionLabelSpec{Title: "Issues", Count: fmt.Sprint(len(linked)), Trailing: func() {
						paneIconButton("ov-open-issues-"+key, "chevron.right", "Open Issues", false).OnClick(func() { st.Navigate(state.Route{Kind: state.RouteIssues}) })
					}}, "", func() {
						if len(linked) == 0 {
							theme.Label(theme.Small, "No linked issues.", theme.Current().TextMuted).Style(style.Padding(0, theme.Space8))
						}
						for _, is := range linked {
							ref := is.Code
							if ref == "" {
								ref = fmt.Sprintf("#%d", is.Number)
							}
							overviewRow("ov-issue-"+key+"-"+is.ID, 0).Label(ref + " " + is.Title).OnClick(func() {
								st.Navigate(state.Route{Kind: state.RouteIssueDetail, ID: is.ID})
							}).Children(func() {
								theme.Icon("circle.inset.filled", theme.IconControl, theme.Current().WarningInk)
								theme.Label(theme.Mono, ref, style.Color{}).Style(style.SingleLine(true))
								theme.Label(theme.Small, is.Title, theme.Current().TextSecondary).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true))
							})
						}
					})
					theme.Divider()
				})
				renderOverviewLinkedPRs(st, threadID, leafID, os, key)
				theme.Divider()
				renderOverviewSubagents(st, threadID, leafID, os, key)
				ui.Show(func() bool {
					_ = st.Track(state.DomainThreads)
					th, _ := st.FindThread(threadID)
					return isCaptainThread(th)
				}, func() {
					theme.Divider()
					renderOverviewCaptainCrew(st, threadID, leafID, os, key)
				})
				theme.Divider()
				renderOverviewDriveSection(st, threadID, leafID, key)
			})
	})

	return root
}

// overviewSection lays out one Overview section: a quiet label, then its
// rows, or one muted line when it is empty.
func overviewSection(key string, label theme.SectionLabelSpec, empty string, rows func()) {
	ui.Column().Key(key).Style(style.Width(style.Fill), style.Gap(theme.Space2)).Children(func() {
		overviewHeading(label)
		if rows == nil {
			theme.Label(theme.Small, empty, style.Color{}).Style(style.Padding(0, theme.Space8))
			return
		}
		rows()
	})
}

// overviewRow is a clickable Overview row: hover fill, title and trailing
// meta laid out by the caller.
func overviewRow(key string, indent float32) ui.Element {
	return theme.ListRow(key, theme.ListRowSpec{}).Style(style.Padding(0, theme.Space8, 0, theme.Space8+indent))
}

func renderOverviewSummaryCard(st *state.AppState, th *protocol.Thread, key string) {
	ui.Column().Key("ov-summary-"+key).
		Style(style.Width(style.Fill), style.Padding(theme.Space4, theme.Space8), style.Gap(theme.Space8)).
		Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
				if th.Branch != "" {
					theme.Icon("arrow.triangle.branch", theme.IconControl, style.Palette.TextMuted)
					theme.Label(theme.Mono, th.Branch, style.Palette.TextMuted).Style(style.Shrink(1), style.MinWidth(0), style.SingleLine(true)).Tooltip(th.Branch)
				}
				ui.Spacer()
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

				if th.ModelID != "" {
					prop("sparkles", th.ModelID)
				}

				if ds := th.DiffStat; ds != nil && (ds.FilesChanged > 0 || ds.Additions > 0 || ds.Deletions > 0) {
					ui.Row().Style(
						style.Align(style.Center),
						style.Gap(theme.Space6),
						style.Height(20),
						style.Padding(0, theme.Space8),
						style.Radius(theme.PillRadius),
						style.Background(func() style.Color { return theme.Current().Hover }),
						style.NoShrink(true),
					).Children(func() {
						theme.Tabular(dynLabel(theme.SmallStrong, fmt.Sprintf("%d files", ds.FilesChanged), func(p theme.Palette) style.Color { return p.TextSecondary })).Style(style.SingleLine(true))
						diffStat(ds.Additions, ds.Deletions)
					})
				}
			})
		})
}

// saveThreadTodos applies update to threadID's todos and persists them over
// thread.update through the state's per-thread save queue.
func (m *Manager) saveThreadTodos(c *ui.Context, st *state.AppState, threadID string, update func([]protocol.TodoItem) []protocol.TodoItem) {
	st.SaveThreadTodos(threadID, update, func(id string, todos []protocol.TodoItem, done func(error)) {
		params := ThreadTodosUpdateParams{ID: id, Todos: todos}
		backend := st.Backend
		if st.Window() == nil {
			done(backend.Call(context.Background(), protocol.MethodThreadUpdate, params, &protocol.Thread{}))
			return
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			err := backend.Call(ctx, protocol.MethodThreadUpdate, params, &protocol.Thread{})
			m.postUICtx(c, st, func() { done(err) })
		}()
	})
}

// overviewActions are the panes Overview's toolbar opens, in order.
var overviewActions = []struct {
	id, icon, title string
	kind            state.PaneKind
}{
	{"files", "folder", "Files", state.PaneFiles},
	{"diffs", "doc.on.doc", "Diffs", state.PaneDiffs},
	{"shell", "terminal", "Shell", state.PaneShell},
	{"preview", "globe", "Preview", state.PaneServicePreview},
	{"setup", "wrench.and.screwdriver", "Setup", state.PaneSetup},
}

// overviewInlineActions is how many of overviewActions fit inline in a
// toolbar of size, after its padding, the project icon and a short name.
// The rest go behind a More panes button, which takes one slot.
func overviewInlineActions(size ui.Reader[ui.Size]) *ui.Memo[int] {
	return ui.NewMemo(func() int {
		w := size.Get().Width
		if w <= 0 {
			return len(overviewActions)
		}
		const nameRoom = 64
		room := w - 2*theme.Space8 - theme.IconControl - nameRoom - 2*theme.Space4
		slot := theme.SizeCompact.Height() + theme.Space4
		if room >= float32(len(overviewActions))*slot {
			return len(overviewActions)
		}
		return max(0, int(room/slot)-1)
	})
}

func (m *Manager) renderOverviewTodos(st *state.AppState, threadID string, os *overviewPaneState, key string) {
	c := ui.Current()
	countText := ui.NewMemo(func() string {
		_ = st.Track(state.DomainThreads)
		th, _ := st.FindThread(threadID)
		if th == nil {
			return ""
		}
		done, total := state.TodoProgress(th.Todos)
		if total == 0 {
			return ""
		}
		return fmt.Sprintf("%d/%d", done, total)
	})

	ui.Column().Key("ov-todos-"+key).Style(style.Width(style.Fill), style.Gap(theme.Space2)).Children(func() {
		ui.Dynamic(func() {
			overviewHeading(theme.SectionLabelSpec{
				Title: "Todos",
				Count: countText.Get(),
				Trailing: func() {
					paneIconButton("ov-add-todo-"+key, "plus", "Add", os.showNewTodo.Get()).OnClick(func() {
						next := !os.showNewTodo.Peek()
						os.showNewTodo.Set(next)
						if next {
							ui.Flush()
							os.todoInput.Focus()
						}
					})
				},
			})
		})

		ui.DynamicOn(countText.Get, func(count string) {
			th, _ := st.FindThread(threadID)
			if th == nil {
				return
			}
			if done, total := state.TodoProgress(th.Todos); total > 0 {
				theme.TaskProgress(done, total).Style(style.Margin(theme.Space4, theme.Space8, theme.Space8, theme.Space8))
			}
		})
		ui.Show(os.showNewTodo, func() {
			ui.Row().Key("ov-todo-new-row-"+key).
				Style(style.Width(style.Fill), style.Padding(theme.Space2, theme.Space8), style.Gap(theme.Space6), style.Align(style.Center)).
				Children(func() {
					addFn := func() {
						txt := strings.TrimSpace(os.newTodoText.Peek())
						if txt == "" {
							return
						}
						os.newTodoText.Set("")
						os.showNewTodo.Set(false)
						item := protocol.TodoItem{
							ID:     fmt.Sprintf("todo-%d", time.Now().UnixNano()),
							Title:  txt,
							Status: "pending",
						}
						m.saveThreadTodos(c, st, threadID, func(todos []protocol.TodoItem) []protocol.TodoItem {
							return append(todos, item)
						})
					}
					inp := theme.Field(os.newTodoText, theme.FieldSpec{Size: theme.SizeCompact}).
						Placeholder("Add thread todo...").
						OnSubmit(addFn)
					inp.Key("ov-todo-input-"+key).
						Ref(&os.todoInput).
						Label("Add thread todo...").
						Style(style.Grow(1))
					paneButton("ov-todo-save-"+key, theme.ButtonPrimary, "checkmark", "Save", false).OnClick(addFn)
				})
		})

		ui.Dynamic(func() {
			_ = st.Track(state.DomainThreads)
			th, _ := st.FindThread(threadID)
			var todos []protocol.TodoItem
			if th != nil {
				todos = th.Todos
			}
			if len(todos) == 0 {
				ui.Show(func() bool { return !os.showNewTodo.Get() }, func() {
					theme.Label(theme.Small, "No todos tracked for this thread yet.", style.Color{}).Style(style.Padding(0, theme.Space8))
				})
				return
			}
			for i := range todos {
				idx := i
				td := todos[i]
				checkedSig := ui.NewSignal(td.Status == "completed")
				firstRun := true
				ui.Watch(checkedSig.Get, func(on, _ bool) {
					if firstRun {
						firstRun = false
						return
					}
					status := "pending"
					if on {
						status = "completed"
					}
					m.saveThreadTodos(c, st, threadID, func(todos []protocol.TodoItem) []protocol.TodoItem {
						if i := slices.IndexFunc(todos, func(t protocol.TodoItem) bool { return t.ID == td.ID }); i >= 0 {
							todos[i].Status = status
						}
						return todos
					})
				})
				row := ui.Row().Key(fmt.Sprintf("ov-todo-%s-%d-%s", key, idx, td.ID)).
					Style(
						style.Width(style.Fill),
						style.MinHeight(theme.RowHeight),
						style.Padding(theme.Space4, theme.Space4, theme.Space4, theme.Space8),
						style.Align(style.Center),
						style.Gap(theme.Space8),
						style.Radius(theme.RowRadius),
						style.Hover(style.Background(style.Palette.SurfaceHover)),
						theme.HoverFade,
					)
				row.Children(func() {
					ui.CheckboxBase(checkedSig).Key(fmt.Sprintf("ov-todo-cb-%s-%d", key, idx)).
						Label("Toggle "+td.Title).Style(style.Width(18), style.Height(22), style.Align(style.Center), style.Justify(style.Center), style.Cursor(style.CursorPointer)).Children(func() {
						ui.Dynamic(func() {
							pal := theme.Current()
							if checkedSig.Get() {
								theme.Icon("checkmark.circle", theme.IconRow, pal.SuccessInk)
							} else {
								theme.Icon("circle", theme.IconRow, pal.TextMuted)
							}
						})
					})
					dynLabel(theme.Body, td.Title, func(p theme.Palette) style.Color {
						if checkedSig.Get() {
							return p.TextMuted
						}
						return p.Text
					}).Style(style.Grow(1), style.Shrink(1), style.Strikethrough(checkedSig.Get))
					if td.Status == "in_progress" {
						ui.Show(func() bool { return !checkedSig.Get() }, func() { theme.WorkingMeter(theme.IconRow).Tooltip("In progress") })
					}
					paneIconButton(fmt.Sprintf("ov-todo-del-%s-%d-%s", key, idx, td.ID), "xmark", "Delete "+td.Title, false).OnClick(func() {
						m.saveThreadTodos(c, st, threadID, func(todos []protocol.TodoItem) []protocol.TodoItem {
							return slices.DeleteFunc(todos, func(t protocol.TodoItem) bool { return t.ID == td.ID })
						})
					})
				})
			}
		})
	})
}

func renderOverviewSubagents(st *state.AppState, threadID, leafID string, os *overviewPaneState, key string) {
	ui.Dynamic(func() {
		_ = st.Track(state.DomainThreads)
		_ = os.crewRev.Get()

		var crewIDs []string
		if th, ok := st.FindThread(threadID); ok && th.CaptainMeta != nil {
			crewIDs = th.CaptainMeta.CrewIDs
		}
		roots, childrenOf := overviewSubagents(threadID, crewIDs, os.crew, slices.Concat(st.Threads, st.Subagents), os.remoteChildren)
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
								theme.Spinner(theme.IconControl, style.Palette.Accent)
							} else {
								theme.Icon(icon, theme.IconControl, style.Palette.TextMuted)
							}
							title := ch.Title
							if title == "" {
								title = ch.ID
							}
							dynLabel(theme.Body, title, func(p theme.Palette) style.Color { return p.Text }).Style(style.Grow(1), style.Shrink(1), style.SingleLine(true))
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

// mergeCaptainCrew resolves the crew listed on a Captain's Overview from the
// fetched roster and the synced thread cache, the same way the sidebar
// Captain row does (state.ResolveCaptainCrew).
func mergeCaptainCrew(captainID string, crewIDs []string, fetched, cached []protocol.Thread) []protocol.Thread {
	captain := protocol.Thread{ID: captainID, CaptainMeta: &protocol.CaptainMeta{CrewIDs: crewIDs}}
	crew, _ := state.ResolveCaptainCrew(captain, fetched, cached)
	return crew
}

func isCrewActive(t protocol.Thread) bool {
	return t.Status == protocol.ThreadStatusWorking || t.Status == protocol.ThreadStatusWaiting
}

func renderOverviewCaptainCrew(st *state.AppState, threadID, leafID string, os *overviewPaneState, key string) {
	ui.Dynamic(func() {
		_ = st.Track(state.DomainThreads)
		_ = os.crewRev.Get()
		th, _ := st.FindThread(threadID)
		if th == nil {
			return
		}
		var crewIDs []string
		if th.CaptainMeta != nil {
			crewIDs = th.CaptainMeta.CrewIDs
		}
		// Prefer the shared roster the sidebar reads: answers and request
		// deltas update it in place (UpdateThreadCopies). The pane's own fetch
		// covers a Captain the shared sync hasn't reached yet.
		roster, shared := st.CaptainRosters[threadID]
		if !shared {
			roster = os.crew
		}
		crew := mergeCaptainCrew(threadID, crewIDs, roster, st.Threads)
		active := 0
		for _, t := range crew {
			if state.CrewWorking(t) {
				active++
			}
		}
		// Still waiting on the first roster fetch while the Captain reports more
		// crew than we can resolve (subagent crew only arrive via the roster).
		pending := !os.crewLoaded && os.crewErr == "" && len(crewIDs) > len(crew)
		retry := func() {
			os.crewErr = ""
			os.loadedChildren = false
			os.crewRev.Set(os.crewRev.Peek() + 1)
		}
		var rows func()
		if os.crewErr != "" || len(crew) > 0 || pending {
			rows = func() {
				// Errors are surfaced even when (possibly stale) rows exist.
				if os.crewErr != "" {
					ui.Row().Style(style.Width(style.Fill), style.Padding(0, theme.Space4, 0, theme.Space8), style.Height(theme.RowHeight), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
						theme.Icon("exclamationmark.triangle", theme.IconControl, style.Palette.Danger)
						dynLabel(theme.Small, "Couldn't load crew: "+os.crewErr, dangerTextColor).Style(style.Grow(1), style.Shrink(1), style.SingleLine(true))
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
						if state.CrewWorking(mb) {
							theme.Spinner(theme.IconControl, style.Palette.Accent)
						} else {
							theme.Icon("person.crop.circle", theme.IconControl, style.Palette.TextMuted)
						}
						dynLabel(theme.Body, title, func(p theme.Palette) style.Color { return p.Text }).Style(style.Grow(1), style.Shrink(1), style.SingleLine(true))
						if st.IsRemoteHost(mb.HostID) {
							theme.NeutralChip(st.HostDisplayName(mb.HostID))
						}
						theme.TonalChip(threadStatusTone(mb.Status), string(mb.Status))
					})
				}
				if pending {
					ui.Row().Style(style.Padding(0, theme.Space8), style.Height(theme.RowHeight), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
						theme.Spinner(12, style.Palette.TextMuted)
						theme.Label(theme.Small, "Loading crew…", style.Color{})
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

func renderOverviewLinkedPRs(st *state.AppState, threadID, leafID string, os *overviewPaneState, key string) {
	ui.Dynamic(func() {
		_ = st.Track(state.DomainData, state.DomainThreads)
		_ = os.crewRev.Get()
		_ = os.pullsUIRrev.Get()
		th, _ := st.FindThread(threadID)
		showClosed := os.showClosedPRs.Get()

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
				theme.Icon("arrow.triangle.pull", theme.IconControl, pullStateTone(theme.Current(), item.State).Solid)
				dynLabel(theme.Body, fmt.Sprintf("#%d %s", item.Number, item.Title), func(p theme.Palette) style.Color { return p.Text }).
					Style(style.Grow(1), style.Shrink(1), style.SingleLine(true))
				if source != nil {
					theme.Label(theme.Small, crewLabel(source), style.Color{}).Style(style.SingleLine(true), style.MaxWidth(160))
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
				if showClosed {
					label, icon = "Hide merged/closed", "chevron.down"
				}
				toggle := overviewRow("ov-pr-toggle-"+key, 0).Style(style.Gap(theme.Space6))
				toggle.OnClick(func() { os.showClosedPRs.Set(!os.showClosedPRs.Peek()) })
				toggle.Children(func() {
					theme.Icon(icon, 11, style.Palette.TextMuted)
					theme.Label(theme.Small, label, style.Color{}).Style(style.SingleLine(true))
				})
				if showClosed {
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
		overviewSection("ov-prs-"+key, theme.SectionLabelSpec{Title: "Linked pull requests", Count: count, Trailing: func() {
			paneIconButton("ov-open-pulls-"+key, "chevron.right", "Open Pull requests", false).OnClick(func() { st.Navigate(state.Route{Kind: state.RoutePulls}) })
		}}, empty, rows)
	})
}

func renderOverviewDriveSection(st *state.AppState, threadID, leafID, key string) {
	ui.Dynamic(func() {
		_ = st.Track(state.DomainData, state.DomainThreads)
		th, _ := st.FindThread(threadID)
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
						theme.Icon("externaldrive", theme.IconControl, style.Palette.TextMuted)
						dynLabel(theme.Body, v.Name, func(p theme.Palette) style.Color { return p.Text }).Style(style.Grow(1), style.Shrink(1), style.SingleLine(true))
						theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("v%d · %d files", v.CurrentVersion, v.FileCount), style.Color{})).Style(style.SingleLine(true))
					})
				}
			}
		}
		overviewSection("ov-drive-"+key, theme.SectionLabelSpec{Title: "Recent Drive volumes", Count: count}, "No Drive volumes attached.", rows)
	})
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

func (m *Manager) pollOverviewPulls(c *ui.Context, st *state.AppState, os *overviewPaneState, threadID string, th *protocol.Thread, reshown, winActive bool, schedule func(time.Duration)) bool {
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
	if initial := ps.FetchedAt.IsZero() && ps.Failures == 0; !initial && !winActive {
		return false
	}
	now := c.Now()
	if now.Before(ps.RetryAt) {
		schedule(ps.RetryAt.Sub(now))
		return true
	}
	if ps.Failures == 0 && !ps.FetchedAt.IsZero() {
		minAge := overviewPullsRefreshInterval
		if reshown {
			minAge = overviewPullsReshowMinAge
		}
		if now.Sub(ps.FetchedAt) < minAge {
			schedule(ps.FetchedAt.Add(overviewPullsRefreshInterval).Sub(now))
			return true
		}
	}

	ps.Loading = true
	os.pullsUIRrev.Set(os.pullsUIRrev.Peek() + 1)
	backend := st.Backend
	gen, created := st.PullsGen(), st.PullsCreated()
	params := protocol.PRListParams{ProjectID: projectID}
	started := time.Now()
	go func() {
		// Bounded so a hung gh still reaches the retry path below.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		res, err := backend.ListPulls(ctx, params)
		cancel()
		m.postUICtx(c, st, func() {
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
			os.pullsUIRrev.Set(os.pullsUIRrev.Peek() + 1)
			os.pullsPollRev.Set(os.pullsPollRev.Peek() + 1)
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

func overviewHeading(spec theme.SectionLabelSpec) {
	icons := map[string]string{"Issues": "circle.inset.filled", "Todos": "checklist", "Captain crew": "person.2", "Subagents & tasks": "point.3.connected.trianglepath.dotted", "Linked pull requests": "arrow.triangle.pull", "Recent Drive volumes": "externaldrive"}
	ui.Row().Style(style.Width(style.Fill), style.Padding(0, theme.Space8), style.MinHeight(theme.RowHeight), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
		if icon := icons[spec.Title]; icon != "" {
			theme.Icon(icon, theme.IconControl, style.Palette.TextMuted)
		}
		theme.Label(theme.BodyStrong, spec.Title, style.Color{}).Style(style.Grow(1), style.MinWidth(0), style.SingleLine(true))
		if spec.Count != "" {
			theme.Label(theme.Mono, spec.Count, style.Palette.TextMuted)
		}
		if spec.Trailing != nil {
			spec.Trailing()
		}
	})
}
