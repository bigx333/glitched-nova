package pages

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type threadsViewTab string

const (
	threadsTabAll      threadsViewTab = "all"
	threadsTabActive   threadsViewTab = "active"
	threadsTabNeedsYou threadsViewTab = "needs_you"
	threadsTabPinned   threadsViewTab = "pinned"
	threadsTabArchived threadsViewTab = "archived"
)

type threadsPageState struct {
	ViewTab       *ui.Signal[threadsViewTab]
	Search        *ui.Signal[string]
	ProjectFilter *ui.Signal[string] // "" or projectID
	Provider      *ui.Signal[string] // "" or providerID
	TagFilter     *ui.Signal[string] // "" or tag name/id
	FolderFilter  *ui.Signal[string] // "" or folderID
	Grouping      *ui.Signal[int]    // 0=Flat, 1=Projects, 2=Folders
	Selected      *ui.Set[string]
	Scroll        *ui.ScrollState
	SearchEl      ui.Element
}

func newThreadsPageState() threadsPageState {
	return threadsPageState{
		ViewTab:       ui.NewSignal(threadsTabAll),
		Search:        ui.NewSignal(""),
		ProjectFilter: ui.NewSignal(""),
		Provider:      ui.NewSignal(""),
		TagFilter:     ui.NewSignal(""),
		FolderFilter:  ui.NewSignal(""),
		Grouping:      ui.NewSignal(0),
		Selected:      ui.NewSet[string](),
		Scroll:        ui.NewScrollState(),
	}
}

func ensureThreadsState(ts *threadsPageState) {
	if ts.ViewTab == nil {
		ts.ViewTab = ui.NewSignal(threadsTabAll)
	}
	if ts.Search == nil {
		ts.Search = ui.NewSignal("")
	}
	if ts.ProjectFilter == nil {
		ts.ProjectFilter = ui.NewSignal("")
	}
	if ts.Provider == nil {
		ts.Provider = ui.NewSignal("")
	}
	if ts.TagFilter == nil {
		ts.TagFilter = ui.NewSignal("")
	}
	if ts.FolderFilter == nil {
		ts.FolderFilter = ui.NewSignal("")
	}
	if ts.Grouping == nil {
		ts.Grouping = ui.NewSignal(0)
	}
	if ts.Selected == nil {
		ts.Selected = ui.NewSet[string]()
	}
	if ts.Scroll == nil {
		ts.Scroll = ui.NewScrollState()
	}
}

// RenderThreads renders Nova's full-page Threads directory with saved views,
// rich filters, grouping modes, multi-select checkboxes, and BulkBar actions.
func (p *Pages) RenderThreads(st *state.AppState) ui.Element {
	p.forHub(st)
	ts := &p.Threads
	ensureThreadsState(ts)
	pal := pagePalette(st)

	// A filter goes with what it filters by.
	filterGoesWith(st, ts.ProjectFilter, func(id string) bool {
		return slices.ContainsFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == id })
	})
	filterGoesWith(st, ts.FolderFilter, func(id string) bool {
		return slices.ContainsFunc(st.Folders, func(f protocol.Folder) bool { return f.ID == id })
	})
	filterGoesWith(st, ts.TagFilter, func(name string) bool {
		return slices.ContainsFunc(st.Tags, func(tg protocol.Tag) bool { return tg.Name == name })
	})

	filtered := ui.NewMemoFunc(func() []protocol.Thread {
		st.Track(state.DomainThreads, state.DomainData)
		return filterThreads(st.Threads, ts)
	}, nil)

	root := pageShell("page-threads", pal)
	root.Children(func() {
		// Toolbar: grouping, search, filters, and the New Thread action.
		pageToolbar("threads-toolbar", pal, func() {
			toolbarLead(func() {
				theme.Segmented(ts.Grouping, "Flat", "Projects", "Folders").
					Key("th-grouping").
					Label("Group threads")
				pageSearch("th-search", ts.Search, &ts.SearchEl, "Search threads by title, code, branch...", 288).Style(s.MaxWidth(func() float32 {
					if w := root.Size().Get().Width; w > 0 && w < 760 {
						return 220
					}
					return 288
				}))

				toolbarFilters(func() {
					renderThreadFilterMenu("th-flt-proj", "Project", ts.ProjectFilter, func(m *ui.Menu) {
						cur := ts.ProjectFilter.Peek()
						m.Item("All projects").Radio(cur == "").OnClick(func() {
							ts.ProjectFilter.Set("")
						})
						for _, pr := range st.Projects {
							id := pr.ID
							m.Item(pr.Name).Radio(cur == id).OnClick(func() {
								ts.ProjectFilter.Set(id)
							})
						}
					}, func() string {
						st.Track(state.DomainData)
						return projectNameOrAll(st, ts.ProjectFilter.Get())
					}, pal)

					renderThreadFilterMenu("th-flt-prov", "Provider", ts.Provider, func(m *ui.Menu) {
						cur := ts.Provider.Peek()
						m.Item("All providers").Radio(cur == "").OnClick(func() {
							ts.Provider.Set("")
						})
						seen := make(map[string]bool)
						for _, pr := range st.Providers {
							seen[pr.ID] = true
							id := pr.ID
							m.Item(pr.Name).Radio(cur == id).OnClick(func() {
								ts.Provider.Set(id)
							})
						}
						for _, th := range st.Threads {
							if th.ProviderID != "" && !seen[th.ProviderID] {
								seen[th.ProviderID] = true
								id := th.ProviderID
								m.Item(id).Radio(cur == id).OnClick(func() {
									ts.Provider.Set(id)
								})
							}
						}
					}, ts.Provider.Get, pal)

					renderThreadFilterMenu("th-flt-tag", "Tag", ts.TagFilter, func(m *ui.Menu) {
						cur := ts.TagFilter.Peek()
						m.Item("All tags").Radio(cur == "").OnClick(func() {
							ts.TagFilter.Set("")
						})
						for _, tg := range st.Tags {
							name := tg.Name
							m.Item(name).Radio(cur == name).OnClick(func() {
								ts.TagFilter.Set(name)
							})
						}
					}, ts.TagFilter.Get, pal)

					renderThreadFilterMenu("th-flt-folder", "Folder", ts.FolderFilter, func(m *ui.Menu) {
						cur := ts.FolderFilter.Peek()
						m.Item("All folders").Radio(cur == "").OnClick(func() {
							ts.FolderFilter.Set("")
						})
						for _, fld := range st.Folders {
							id := fld.ID
							m.Item(fld.Name).Radio(cur == id).OnClick(func() {
								ts.FolderFilter.Set(id)
							})
						}
					}, func() string {
						st.Track(state.DomainData)
						return folderNameOrAll(st, ts.FolderFilter.Get())
					}, pal)

					ui.Show(func() bool {
						return ts.Search.Get() != "" || ts.ProjectFilter.Get() != "" || ts.Provider.Get() != "" || ts.TagFilter.Get() != "" || ts.FolderFilter.Get() != ""
					}, func() {
						ghostActionButton("th-flt-clear", "xmark", "Reset", func() {
							ts.Search.Set("")
							ts.ProjectFilter.Set("")
							ts.Provider.Set("")
							ts.TagFilter.Set("")
							ts.FolderFilter.Set("")
						})
					})
				})
			})
			pageAction("th-new-btn", "square.and.pencil", "New Thread", func() bool {
				return len(filtered.Get()) > 0
			}, func() {
				st.Navigate(state.Route{Kind: state.RouteNew})
			})
		})

		// Saved views as quiet text tabs.
		counts := ui.NewMemo(func() threadTabCounts {
			st.Track(state.DomainThreads)
			return countThreadsByTab(st.Threads)
		})
		pageTabRow("threads-tabs", pal, func() {
			for _, t := range []struct {
				key, label string
				tab        threadsViewTab
				count      func(threadTabCounts) int
			}{
				{"th-tab-all", "All", threadsTabAll, func(c threadTabCounts) int { return c.all }},
				{"th-tab-active", "Active", threadsTabActive, func(c threadTabCounts) int { return c.active }},
				{"th-tab-needs", "Needs You", threadsTabNeedsYou, func(c threadTabCounts) int { return c.needsYou }},
				{"th-tab-pinned", "Pinned", threadsTabPinned, func(c threadTabCounts) int { return c.pinned }},
				{"th-tab-archived", "Archived", threadsTabArchived, func(c threadTabCounts) int { return c.archived }},
			} {
				tab := t.tab
				getCount := t.count
				pageTab(pageTabSpec{
					Key: t.key, Group: "threads", Label: t.label,
					Count:  func() string { return fmt.Sprintf("%d", getCount(counts.Get())) },
					Active: func() bool { return ts.ViewTab.Get() == tab },
					OnClick: func() {
						ts.ViewTab.Set(tab)
					},
				}, pal)
			}
		})

		// BulkBar appears whenever 1+ threads are selected
		selectedIDs := ui.NewMemoFunc(func() []string {
			return selectedThreadIDs(filtered.Get(), ts.Selected)
		}, slices.Equal)
		anySelected := ui.NewMemo(func() bool {
			return len(selectedIDs.Get()) > 0
		})
		ui.Show(anySelected.Get, func() {
			renderThreadsBulkBar(st, ts, selectedIDs, pal)
		})

		ui.Show(func() bool { return len(filtered.Get()) == 0 }, func() {
			renderThreadsEmpty(st, ts)
		}, func() {
			allSelected := func() bool {
				vis := filtered.Get()
				return len(vis) > 0 && len(selectedIDs.Get()) == len(vis)
			}
			compact := listHeader("th-list-hdr", "th-select-all", func() string {
				return fmt.Sprintf("%d threads", len(filtered.Get()))
			}, func() {
				vis := filtered.Peek()
				if len(vis) > 0 && len(selectedIDs.Peek()) == len(vis) {
					ts.Selected.Clear()
				} else {
					for _, th := range vis {
						ts.Selected.Add(th.ID)
					}
				}
			}, allSelected, func() {
				columnTitle("Project / Branch", colWhere)
				columnTitle("Changes", colDiff)
				columnTitle("Model", colModel)
				columnTitle("Updated", colDate)
			}, pal, 1040)

			pageList("th-list-scroll", ts.Scroll).Children(func() {
				ui.Dynamic(func() {
					list := filtered.Get()
					narrow := compact.Get()
					switch ts.Grouping.Get() {
					case 1:
						renderThreadsDirByProject(st, ts, list, anySelected.Get, pal, narrow)
					case 2:
						renderThreadsDirByFolder(st, ts, list, anySelected.Get, pal, narrow)
					default:
						renderThreadGroup(st, ts, "flat", "", "Threads", list, anySelected.Get, pal, narrow)
					}
				})
			})
		})
	})
	return root
}

// renderThreadsEmpty explains an empty directory: no threads at all, or none
// that match the current view and filters.
func renderThreadsEmpty(st *state.AppState, ts *threadsPageState) {
	ui.DynamicOn(func() bool {
		st.Track(state.DomainThreads)
		return len(st.Threads) > 0
	}, func(filteredOut bool) {
		spec := theme.EmptyStateSpec{
			Icon:  "bubble.left.and.bubble.right",
			Title: "No threads yet",
			Body:  "A thread is one agent working on one task in a project. Start one and it shows up here.",
			Action: func() {
				primaryActionButton("th-empty-new", "square.and.pencil", "New Thread", func() {
					st.Navigate(state.Route{Kind: state.RouteNew})
				})
			},
			Hints: []theme.EmptyHint{
				{Keys: []string{"⌘", "N"}, Text: "Start a new thread from anywhere"},
				{Keys: []string{"⌘", "K"}, Text: "Jump to a thread, issue, or page"},
				{Keys: []string{"⇧", "⌘", "U"}, Text: "Go to the next thread that needs you"},
			},
		}
		if filteredOut {
			spec.Icon = "magnifyingglass"
			spec.Title = "No threads match"
			spec.Body = "Nothing in this view matches the search and filters. Clear them to see every thread."
			spec.Action = func() {
				subtleActionButton("th-empty-reset", "xmark", "Clear Filters", false, func() {
					ts.ViewTab.Set(threadsTabAll)
					ts.Search.Set("")
					ts.ProjectFilter.Set("")
					ts.Provider.Set("")
					ts.TagFilter.Set("")
					ts.FolderFilter.Set("")
				})
				primaryActionButton("th-empty-new", "square.and.pencil", "New Thread", func() {
					st.Navigate(state.Route{Kind: state.RouteNew})
				})
			}
			spec.Hints = spec.Hints[:1]
		}
		theme.EmptyStateWith(spec)
	})
}

type threadTabCounts struct {
	all, active, needsYou, pinned, archived int
}

func countThreadsByTab(threads []protocol.Thread) threadTabCounts {
	var c threadTabCounts
	for _, th := range threads {
		if th.Archived {
			c.archived++
			continue
		}
		c.all++
		if !th.Settled {
			c.active++
		}
		if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting {
			c.needsYou++
		}
		if th.Pinned {
			c.pinned++
		}
	}
	return c
}

func filterThreads(threads []protocol.Thread, ts *threadsPageState) []protocol.Thread {
	viewTab := ts.ViewTab.Get()
	projectFilter := ts.ProjectFilter.Get()
	provider := ts.Provider.Get()
	folderFilter := ts.FolderFilter.Get()
	tagFilter := ts.TagFilter.Get()
	search := ts.Search.Get()

	out := make([]protocol.Thread, 0, len(threads))
	for _, th := range threads {
		switch viewTab {
		case threadsTabArchived:
			if !th.Archived {
				continue
			}
		case threadsTabActive:
			if th.Archived || th.Settled {
				continue
			}
		case threadsTabNeedsYou:
			if th.Archived || (!th.NeedsAttention && th.Status != protocol.ThreadStatusWaiting) {
				continue
			}
		case threadsTabPinned:
			if th.Archived || !th.Pinned {
				continue
			}
		default:
			if th.Archived {
				continue
			}
		}

		if projectFilter != "" && th.ProjectID != projectFilter {
			continue
		}
		if provider != "" && th.ProviderID != provider {
			continue
		}
		if folderFilter != "" && th.FolderID != folderFilter {
			continue
		}
		if tagFilter != "" && !slices.Contains(th.Tags, tagFilter) {
			continue
		}
		if !matchesQuery(search, th.Title, th.Code, th.Branch, th.ModelID, strings.Join(th.Tags, " ")) {
			continue
		}
		out = append(out, th)
	}
	return out
}

func selectedThreadIDs(visible []protocol.Thread, sel *ui.Set[string]) []string {
	if sel == nil {
		return nil
	}
	_ = sel.Len()
	out := make([]string, 0)
	for _, th := range visible {
		if sel.PeekHas(th.ID) {
			out = append(out, th.ID)
		}
	}
	return out
}

func renderFilterMenu(key, label string, active func() bool, build func(m *ui.Menu), display func() string, pal *ui.Memo[theme.Palette]) {
	textFn := func() string {
		if d := display(); d != "" {
			return label + ": " + d
		}
		return label
	}
	btn := ui.ButtonBase().Key(key).Label(textFn).
		Style(
			s.Height(theme.SizeDefault.Height()),
			s.Padding(0, theme.Space8),
			s.Gap(theme.Space6),
			s.Align(s.Center),
			s.Justify(s.Center),
			s.Radius(theme.ControlRadius),
			s.Cursor(s.CursorPointer),
			s.NoShrink(true),
			theme.BodyStrong.StyleAttr(),
			theme.PressFade,
			s.Dynamic(func() s.Attr {
				p := pal.Get()
				if active != nil && active() {
					return s.Of(
						s.Background(p.Card),
						s.TextColor(p.Text),
						s.BorderWidth(theme.HairlineWidth),
						s.BorderColor(p.Border),
						s.Hover(s.Background(p.CardHover)),
					)
				}
				return s.Of(
					s.Background(s.Transparent),
					s.TextColor(p.TextSecondary),
					s.BorderWidth(0),
					s.Hover(s.Background(p.Hover), s.TextColor(p.Text)),
				)
			}),
		)
	btn.PopoverMenuButton(build)
	btn.Children(func() {
		ui.Text(textFn).Style(s.SingleLine(true))
		theme.Icon("chevron.down", 10, s.Palette.TextMuted)
	})
}

func renderThreadFilterMenu(key, label string, current *ui.Signal[string], build func(m *ui.Menu), display func() string, pal *ui.Memo[theme.Palette]) {
	renderFilterMenu(key, label, func() bool { return current.Get() != "" }, build, display, pal)
}

// bulkBar lays out the selection bar: the count and Clear on the left, the
// actions on the right.
func bulkBar(key, clearKey string, count func() int, onClear func(), actions func(), pal *ui.Memo[theme.Palette]) {
	ui.Row().Key(key).
		Style(s.Width(s.Fill), s.Height(theme.PageBarHeight), s.Padding(0, theme.Space16), s.Align(s.Center), s.Justify(s.SpaceBetween), s.Gap(theme.Space8), s.Background(func() s.Color { return pal.Get().Card }), s.NoShrink(true)).
		Children(func() {
			toolbarGroup(func() {
				ui.Row().
					Style(
						s.Align(s.Center), s.Justify(s.Center),
						s.Height(20), s.MinWidth(20), s.Padding(0, theme.Space8),
						s.Radius(theme.PillRadius),
						s.Background(func() s.Color { return pal.Get().Tone(theme.ToneAccent).Soft }),
						s.NoShrink(true),
					).
					Children(func() {
						theme.Tabular(theme.SmallStrong.Apply(ui.Text(func() string {
							return fmt.Sprintf("%d selected", count())
						}))).Style(s.TextColor(func() s.Color { return pal.Get().Tone(theme.ToneAccent).Ink }), s.SingleLine(true))
					})
				ghostActionButton(clearKey, "xmark", "Clear", onClear)
			})
			ui.Row().Style(s.Align(s.Center), s.Gap(theme.Space6)).Children(actions)
		})
	hairlineH()
}

func undoUnread(cur *protocol.Thread, tried, was protocol.Thread) {
	back(&cur.UnreadCount, tried.UnreadCount, was.UnreadCount)
}

func undoFolder(cur *protocol.Thread, tried, was protocol.Thread) {
	back(&cur.FolderID, tried.FolderID, was.FolderID)
}

func renderThreadsBulkBar(st *state.AppState, ts *threadsPageState, selectedIDs *ui.Memo[[]string], pal *ui.Memo[theme.Palette]) {
	bulkBar("threads-bulk-bar", "bulk-clear", func() int { return len(selectedIDs.Get()) }, func() { ts.Selected.Clear() }, func() {
		subtleActionButton("bulk-read", "checkmark", "Mark Read", false, func() {
			threadChange{
				change: func(th *protocol.Thread) { th.UnreadCount = 0 },
				undo:   undoUnread,
				call:   func(ctx context.Context, id string) error { return st.Backend.MarkThreadRead(ctx, id, false) },
				done: func(n int) {
					st.PushToast(state.ToastInfo, "Marked read", fmt.Sprintf("Updated %d threads", n))
				},
				failed: "Not marked read",
			}.run(st, selectedIDs.Peek())
		})
		subtleActionButton("bulk-unread", "circle.inset.filled", "Mark Unread", false, func() {
			threadChange{
				change: func(th *protocol.Thread) { th.UnreadCount = max(1, th.UnreadCount) },
				undo:   undoUnread,
				call:   func(ctx context.Context, id string) error { return st.Backend.MarkThreadRead(ctx, id, true) },
				failed: "Not marked unread",
			}.run(st, selectedIDs.Peek())
		})
		subtleActionButton("bulk-settle", "checkmark", "Settle", false, func() {
			ids := selectedIDs.Peek()
			ts.Selected.Clear()
			threadChange{
				change: func(th *protocol.Thread) { th.Settled = true },
				undo:   func(cur *protocol.Thread, tried, was protocol.Thread) { back(&cur.Settled, tried.Settled, was.Settled) },
				call:   func(ctx context.Context, id string) error { return st.Backend.SettleThread(ctx, id, true) },
				failed: "Not settled",
			}.run(st, ids)
		})
		subtleActionButton("bulk-archive", "tray.full", "Archive", false, func() {
			ids := selectedIDs.Peek()
			ts.Selected.Clear()
			threadChange{
				change: func(th *protocol.Thread) { th.Archived = true },
				undo: func(cur *protocol.Thread, tried, was protocol.Thread) {
					back(&cur.Archived, tried.Archived, was.Archived)
				},
				call: func(ctx context.Context, id string) error { return st.Backend.ArchiveThread(ctx, id, true) },
				done: func(n int) {
					st.PushToast(state.ToastInfo, "Archived threads", fmt.Sprintf("Archived %d threads", n))
				},
				failed: "Not archived",
			}.run(st, ids)
		})

		// Add Tag popover menu
		tagBtn := subtleActionButton("bulk-tag", "tag", "Add Tag", false, nil)
		tagBtn.PopoverMenuButton(func(m *ui.Menu) {
			if len(st.Tags) == 0 {
				m.Item("No tags defined").Disabled(true)
				return
			}
			for _, tg := range st.Tags {
				tag := tg
				m.Item(tag.Name).OnClick(func() {
					threadChange{
						change: func(th *protocol.Thread) {
							if !slices.Contains(th.Tags, tag.Name) {
								th.Tags = append(slices.Clone(th.Tags), tag.Name)
							}
						},
						undo: func(cur *protocol.Thread, _, was protocol.Thread) {
							if !slices.Contains(was.Tags, tag.Name) {
								cur.Tags = slices.DeleteFunc(slices.Clone(cur.Tags), func(name string) bool { return name == tag.Name })
							}
						},
						call: func(ctx context.Context, id string) error {
							return st.Backend.Call(ctx, protocol.MethodTagAssign, protocol.TagThreadParams{TagID: tag.ID, ThreadID: id}, nil)
						},
						done: func(n int) {
							st.PushToast(state.ToastSuccess, "Tag added", fmt.Sprintf("Tagged %d threads with %s", n, tag.Name))
						},
						failed: "Not tagged",
					}.run(st, selectedIDs.Peek())
				})
			}
		}, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: s.End}})

		// Move to Folder popover menu
		fldBtn := subtleActionButton("bulk-folder", "folder", "Move to Folder", false, nil)
		fldBtn.PopoverMenuButton(func(m *ui.Menu) {
			m.Item("Unfiled").OnClick(func() {
				ids := selectedIDs.Peek()
				folderOf := make(map[string]string, len(ids))
				for _, id := range ids {
					if th, ok := st.FindThread(id); ok {
						folderOf[id] = th.FolderID
					}
				}
				threadChange{
					change: func(th *protocol.Thread) { th.FolderID = "" },
					undo:   undoFolder,
					call: func(ctx context.Context, id string) error {
						var err error
						if folder := folderOf[id]; folder != "" {
							err = st.Backend.Call(ctx, protocol.MethodFolderUnassign, protocol.FolderThreadParams{FolderID: folder, ThreadID: id}, nil)
							if err == nil {
								return nil
							}
						}
						empty := ""
						if _, uerr := st.Backend.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: id, FolderID: &empty}); uerr != nil {
							return cmp.Or(err, uerr)
						}
						return nil
					},
					done: func(n int) {
						st.PushToast(state.ToastSuccess, "Removed from folder", fmt.Sprintf("Moved %d threads to Unfiled", n))
					},
					failed: "Not moved",
				}.run(st, ids)
			})
			for _, fld := range st.Folders {
				f := fld
				m.Item(f.Name).OnClick(func() {
					threadChange{
						change: func(th *protocol.Thread) { th.FolderID = f.ID },
						undo:   undoFolder,
						call: func(ctx context.Context, id string) error {
							return st.Backend.Call(ctx, protocol.MethodFolderAssign, protocol.FolderThreadParams{FolderID: f.ID, ThreadID: id}, nil)
						},
						done: func(n int) {
							st.PushToast(state.ToastSuccess, "Moved to folder", fmt.Sprintf("Moved %d threads to %s", n, f.Name))
						},
						failed: "Not moved",
					}.run(st, selectedIDs.Peek())
				})
			}
		}, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: s.End}})

		subtleActionButton("bulk-delete", "trash", "Delete", true, func() {
			ids := selectedIDs.Peek()
			toDelete := append([]string(nil), ids...)
			st.Modal = &state.ModalState{
				Kind:         "confirm",
				Title:        fmt.Sprintf("Delete %d thread(s)?", len(toDelete)),
				Body:         "This deletes the selected threads permanently.",
				ConfirmLabel: "Delete",
				Danger:       true,
				OnConfirm: func() {
					ts.Selected.Clear()
					// They go once the hub has deleted them.
					deleteThreads(st, toDelete, protocol.ThreadDeleteParams{})
				},
			}
			st.Touch(state.DomainModal)
		})
	}, pal)
}

// deleteThreads deletes threads, asking about the sandboxes that would go too.
func deleteThreads(st *state.AppState, ids []string, how protocol.ThreadDeleteParams) {
	threadChange{
		call: func(ctx context.Context, id string) error {
			p := how
			p.ID = id
			return st.Backend.DeleteThread(ctx, p)
		},
		gone: true,
		done: func(n int) {
			st.PushToast(state.ToastInfo, "Deleted threads", fmt.Sprintf("Removed %d threads", n))
		},
		failed: "Not deleted",
		ask: func(refused []string, sandboxes []protocol.SandboxDeletePreview) {
			what := "this thread"
			if len(refused) > 1 {
				what = "these threads"
			}
			st.ConfirmSandboxDeletes(what, sandboxes, func(allowLoss bool) {
				deleteThreads(st, refused, protocol.ThreadDeleteParams{DeleteSandbox: true, AllowHistoryLoss: allowLoss})
			})
		},
	}.run(st, ids)
}

func renderThreadsDirByProject(st *state.AppState, ts *threadsPageState, threads []protocol.Thread, anySelected func() bool, pal *ui.Memo[theme.Palette], narrow bool) {
	byProj := make(map[string][]protocol.Thread)
	for _, th := range threads {
		byProj[th.ProjectID] = append(byProj[th.ProjectID], th)
	}
	for _, pr := range st.Projects {
		if list := byProj[pr.ID]; len(list) > 0 {
			renderThreadGroup(st, ts, "proj", "-"+pr.ID, pr.Name, list, anySelected, pal, narrow)
		}
	}
	// Threads of removed projects fall back to Scratch, in incoming order.
	var scratch []protocol.Thread
	for _, th := range threads {
		if !slices.ContainsFunc(st.Projects, func(p protocol.Project) bool { return p.ID == th.ProjectID }) {
			scratch = append(scratch, th)
		}
	}
	if len(scratch) > 0 {
		renderThreadGroup(st, ts, "proj", "-scratch", "Scratch", scratch, anySelected, pal, narrow)
	}
}

func renderThreadsDirByFolder(st *state.AppState, ts *threadsPageState, threads []protocol.Thread, anySelected func() bool, pal *ui.Memo[theme.Palette], narrow bool) {
	byFld := make(map[string][]protocol.Thread)
	for _, th := range threads {
		id := th.FolderID
		if !slices.ContainsFunc(st.Folders, func(f protocol.Folder) bool { return f.ID == id }) {
			id = "" // Its folder is gone.
		}
		byFld[id] = append(byFld[id], th)
	}
	for _, fld := range st.Folders {
		if list := byFld[fld.ID]; len(list) > 0 {
			renderThreadGroup(st, ts, "fld", "-"+fld.ID, fld.Name, list, anySelected, pal, narrow)
		}
	}
	if unfiled := byFld[""]; len(unfiled) > 0 {
		renderThreadGroup(st, ts, "fld", "-unfiled", "Unfiled", unfiled, anySelected, pal, narrow)
	}
}

// renderThreadGroup builds one group: a section label and its rows, keyed
// th-<kind>-grp<suffix>, th-<kind>-hdr<suffix> and th-<kind>-rows<suffix>.
func renderThreadGroup(st *state.AppState, ts *threadsPageState, kind, suffix, title string, list []protocol.Thread, anySelected func() bool, pal *ui.Memo[theme.Palette], narrow bool) {
	ui.Column().Key("th-" + kind + "-grp" + suffix).Style(s.Width(s.Fill)).Children(func() {
		if kind != "flat" {
			groupLabel("th-"+kind+"-hdr"+suffix, title, len(list), s.Color{})
		}
		ui.Column().Key("th-" + kind + "-rows" + suffix).Style(s.Width(s.Fill)).Children(func() {
			for _, th := range list {
				renderThreadDirectoryRow(st, ts, th, anySelected, pal, narrow)
			}
		})
	})
}

// threadStatusGlyph builds the 16px leading status column of a thread row.
func threadStatusGlyph(th protocol.Thread) {
	ui.Row().Style(s.Width(theme.IconRow), s.Height(theme.IconRow), s.Align(s.Center), s.Justify(s.Center), s.NoShrink(true)).Children(func() {
		switch {
		case th.Status == protocol.ThreadStatusWorking:
			theme.Activity(14, true)
		case th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting:
			theme.Lamp(s.Palette.Warning)
		case th.Status == protocol.ThreadStatusError:
			theme.Lamp(s.Palette.Danger)
		case th.Settled:
			theme.Icon("checkmark", 12, s.Palette.Success)
		case th.UnreadCount > 0:
			hollowDot(s.Palette.TextMuted)
		default:
			ui.Box().Style(s.Width(7), s.Height(7), s.Radius(3.5), s.BorderWidth(1.5), s.BorderColor(func() s.Color { return theme.Current().TextFaint }), s.NoShrink(true))
		}
	})
}

func renderThreadDirectoryRow(st *state.AppState, ts *threadsPageState, th protocol.Thread, anySelected func() bool, pal *ui.Memo[theme.Palette], narrow bool) {
	tid := th.ID
	checked := func() bool { return ts.Selected.Has(tid) }
	hovered := ui.NewSignal(false)

	row := ui.Row().Key("th-dir-row-"+tid).
		Style(
			s.Width(s.Fill), s.Padding(0, theme.Space8), s.Gap(theme.Space8), s.Align(s.Center), s.NoShrink(true),
			s.Height(recordHeight(narrow)), s.Radius(theme.RowRadius), theme.HoverFade,
			s.Dynamic(func() s.Attr {
				cp := pal.Get()
				if checked() {
					return s.Background(cp.Active)
				}
				return s.Of(
					s.Background(s.Transparent),
					s.Hover(s.Background(cp.Hover)),
					s.Pressed(s.Background(cp.Active)),
				)
			}),
		).
		OnHover(func(in bool) { hovered.Set(in) })

	row.Children(func() {
		rowCheck("th-chk-"+tid, checked, func() bool { return hovered.Get() || anySelected() }, func() {
			ts.Selected.Toggle(tid)
		}, pal)

		title := th.Title
		if title == "" {
			title = "Untitled thread"
		}
		openBtn := ui.ButtonBase().Key("th-open-"+tid).
			Style(s.Grow(1), s.MinWidth(0), s.Shrink(1), s.Height(s.Fill), s.Align(s.Center), s.Gap(theme.Space8), s.Cursor(s.CursorPointer)).
			Label(th.Title)
		openBtn.OnClick(func() {
			st.OpenOrFocusThread(tid)
		})
		openBtn.Children(func() {
			threadStatusGlyph(th)
			if !narrow {
				codeCell(th.Code)
			}
			recordLines(narrow, func() {
				t := rowTitle(title)
				if th.UnreadCount == 0 && th.Settled {
					t.Style(s.TextColor(func() s.Color { return pal.Get().TextSecondary }))
				}
				switch {
				case th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting:
					theme.TonalChip(theme.ToneWarning, "Needs You")
				case th.Status == protocol.ThreadStatusError:
					theme.TonalChip(theme.ToneDanger, "Error")
				}
				if st.IsRemoteHost(th.HostID) {
					hostID := th.HostID
					ui.DynamicOn(func() state.BoatStatus {
						st.Track(state.DomainData)
						return st.SandboxStatus(hostID)
					}, func(status state.BoatStatus) {
						if status.Label == "" {
							return
						}
						theme.Chip(theme.ChipSpec{
							Kind:  theme.ChipTonal,
							Tone:  status.Tone,
							Icon:  status.Icon(),
							Label: status.Label,
						}).Tooltip(status.Detail)
					})
				}
				if th.Pinned {
					theme.Icon("pin", 12, s.Palette.TextMuted)
				}
				if narrow {
					ui.Spacer()
					dateCell(th.UpdatedAt)
				}
			}, func() {
				if narrow {
					theme.Label(theme.Readout, th.Code, s.Palette.TextMuted).Style(s.SingleLine(true), s.NoShrink(true))
				}
				for i, tg := range th.Tags {
					if i == 2 {
						theme.NeutralChip(fmt.Sprintf("+%d", len(th.Tags)-2)).Tooltip(strings.Join(th.Tags, ", "))
						break
					}
					tagName := tg
					ui.DynamicOn(func() s.Color { return threadTagColor(st, tagName, pal.Get()) }, func(c s.Color) {
						theme.DotChip(c, tagName)
					})
				}
				where := threadProjectLabel(st, th.ProjectID)
				if th.Branch != "" {
					where += " · " + th.Branch
				}
				if narrow {
					if th.FolderID != "" {
						where += " · " + folderName(st, th.FolderID)
					}
					recordMeta(where)
					ui.Spacer()
					if th.DiffStat != nil && (th.DiffStat.Additions > 0 || th.DiffStat.Deletions > 0) {
						diffStat(th.DiffStat.Additions, th.DiffStat.Deletions)
					}
					recordMeta(th.ModelID)
					return
				}
				ui.Spacer()
				// The branch gives way first, so the folder always shows.
				ui.Row().Style(s.Width(colWhere), s.Justify(s.End), s.Align(s.Center), s.Gap(theme.Space4), s.NoShrink(true)).Children(func() {
					recordMeta(where)
					if th.FolderID != "" {
						theme.Small.Apply(ui.Text("· "+folderName(st, th.FolderID))).Style(s.TextColor(s.Palette.TextMuted), s.SingleLine(true), s.MaxWidth(colWhere/2), s.NoShrink(true))
					}
				})
				ui.Row().Style(s.Width(colDiff), s.Justify(s.End), s.NoShrink(true)).Children(func() {
					if th.DiffStat != nil && (th.DiffStat.Additions > 0 || th.DiffStat.Deletions > 0) {
						diffStat(th.DiffStat.Additions, th.DiffStat.Deletions)
					}
				})
				cell(theme.Readout, th.ModelID, s.Palette.TextMuted, colModel).Tooltip(th.ModelID)
				dateCell(th.UpdatedAt)
			})
		})
	})
}

// threadTagColor returns the tag's own color, or the info hue.
func threadTagColor(st *state.AppState, name string, pal theme.Palette) s.Color {
	for _, tg := range st.Tags {
		if tg.Name == name || tg.ID == name {
			return parseColorOr(tg.Color, pal.Info)
		}
	}
	return pal.Info
}

func renderCheckToggle(key string, checked func() bool, onToggle func(), pal *ui.Memo[theme.Palette]) {
	checkToggle(key, checked, onToggle, pal)
}

// checkToggle builds a 16px check box: accent when checked, a strong edge
// otherwise.
func checkToggle(key string, checked func() bool, onToggle func(), pal *ui.Memo[theme.Palette]) ui.Element {
	if checked == nil {
		checked = func() bool { return false }
	}
	box := ui.ButtonBase().Key(key).
		Style(
			s.Width(16), s.Height(16),
			s.Align(s.Center), s.Justify(s.Center),
			s.Radius(theme.KbdRadius),
			s.NoShrink(true),
			s.Cursor(s.CursorPointer),
			s.BorderWidth(theme.HairlineWidth),
			theme.HoverFade,
			s.Dynamic(func() s.Attr {
				p := pal.Get()
				if checked() {
					return s.Of(s.Background(p.Accent), s.BorderColor(p.Accent))
				}
				return s.Of(
					s.Background(s.Transparent),
					s.BorderColor(p.BorderStrong),
					s.Hover(s.Background(p.Hover), s.BorderColor(p.TextMuted)),
				)
			}),
		).
		Label("Toggle selection")
	if onToggle != nil {
		box.OnClick(onToggle)
	}
	return box.Children(func() {
		ui.Show(checked, func() {
			theme.Icon("checkmark", 10, s.Palette.AccentText)
		})
	})
}

// threadProjectLabel names a thread's project, falling back to "Scratch" when
// the project was removed so rows match the Scratch grouping instead of
// showing a raw project ID.
func threadProjectLabel(st *state.AppState, projectID string) string {
	if !slices.ContainsFunc(st.Projects, func(p protocol.Project) bool { return p.ID == projectID }) {
		return "Scratch"
	}
	return projectName(st, projectID)
}

func projectNameOrAll(st *state.AppState, id string) string {
	if id == "" {
		return ""
	}
	return projectName(st, id)
}

func folderNameOrAll(st *state.AppState, id string) string {
	if id == "" {
		return ""
	}
	return folderName(st, id)
}
