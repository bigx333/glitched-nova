package pages

import (
	"context"
	"fmt"
	"slices"
	"strings"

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
	ViewTab       threadsViewTab
	Search        string
	ProjectFilter string // "" or projectID
	Provider      string // "" or providerID
	TagFilter     string // "" or tag name/id
	FolderFilter  string // "" or folderID
	Grouping      int    // 0=Flat, 1=Projects, 2=Folders
	Selected      map[string]bool
	Scroll        ui.ScrollState
	SearchHandle  ui.Handle
}

func newThreadsPageState() threadsPageState {
	return threadsPageState{
		ViewTab:  threadsTabAll,
		Selected: make(map[string]bool),
	}
}

// RenderThreads renders Nova's full-page Threads directory with saved views,
// rich filters, grouping modes, multi-select checkboxes, and BulkBar actions.
func (p *Pages) RenderThreads(c *ui.Context, st *state.AppState) ui.Element {
	ts := &p.Threads
	if ts.Selected == nil {
		ts.Selected = make(map[string]bool)
	}
	// Clear a project filter whose project was removed.
	if ts.ProjectFilter != "" && !slices.ContainsFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == ts.ProjectFilter }) {
		ts.ProjectFilter = ""
	}

	filtered := filterThreads(st.Threads, ts)
	root := pageShell(c, "page-threads")
	root.Children(func() {
		// Toolbar: grouping, search, filters, and the New Thread action.
		pageToolbar(c, "threads-toolbar", func() {
			toolbarLead(c, func() {
				theme.Segmented(c.Key("th-grouping"), &ts.Grouping, "Flat", "Projects", "Folders").
					Label("Group threads")
				pageSearch(c, "th-search", &ts.Search, &ts.SearchHandle, "Search threads by title, code, branch...", 300)

				toolbarFilters(c, func() {
					renderThreadFilterMenu(c, "th-flt-proj", "Project", ts.ProjectFilter, func(m *ui.Menu) {
						if m.Item("All projects").Radio(ts.ProjectFilter == "").Chosen() {
							ts.ProjectFilter = ""
						}
						for _, pr := range st.Projects {
							id := pr.ID
							if m.Item(pr.Name).Radio(ts.ProjectFilter == id).Chosen() {
								ts.ProjectFilter = id
							}
						}
					}, projectNameOrAll(st, ts.ProjectFilter))

					renderThreadFilterMenu(c, "th-flt-prov", "Provider", ts.Provider, func(m *ui.Menu) {
						if m.Item("All providers").Radio(ts.Provider == "").Chosen() {
							ts.Provider = ""
						}
						seen := make(map[string]bool)
						for _, pr := range st.Providers {
							seen[pr.ID] = true
							id := pr.ID
							if m.Item(pr.Name).Radio(ts.Provider == id).Chosen() {
								ts.Provider = id
							}
						}
						for _, th := range st.Threads {
							if th.ProviderID != "" && !seen[th.ProviderID] {
								seen[th.ProviderID] = true
								id := th.ProviderID
								if m.Item(id).Radio(ts.Provider == id).Chosen() {
									ts.Provider = id
								}
							}
						}
					}, ts.Provider)

					renderThreadFilterMenu(c, "th-flt-tag", "Tag", ts.TagFilter, func(m *ui.Menu) {
						if m.Item("All tags").Radio(ts.TagFilter == "").Chosen() {
							ts.TagFilter = ""
						}
						for _, tg := range st.Tags {
							name := tg.Name
							if m.Item(name).Radio(ts.TagFilter == name).Chosen() {
								ts.TagFilter = name
							}
						}
					}, ts.TagFilter)

					renderThreadFilterMenu(c, "th-flt-folder", "Folder", ts.FolderFilter, func(m *ui.Menu) {
						if m.Item("All folders").Radio(ts.FolderFilter == "").Chosen() {
							ts.FolderFilter = ""
						}
						for _, fld := range st.Folders {
							id := fld.ID
							if m.Item(fld.Name).Radio(ts.FolderFilter == id).Chosen() {
								ts.FolderFilter = id
							}
						}
					}, folderNameOrAll(st, ts.FolderFilter))

					if ts.Search != "" || ts.ProjectFilter != "" || ts.Provider != "" || ts.TagFilter != "" || ts.FolderFilter != "" {
						ghostActionButton(c, "th-flt-clear", "xmark", "Reset", func() {
							ts.Search = ""
							ts.ProjectFilter = ""
							ts.Provider = ""
							ts.TagFilter = ""
							ts.FolderFilter = ""
						})
					}
				})
			})
			pageAction(c, "th-new-btn", "square.and.pencil", "New Thread", len(filtered) > 0, func() {
				st.Navigate(state.Route{Kind: state.RouteNew})
			})
		})

		// Saved views as quiet text tabs.
		counts := countThreadsByTab(st.Threads)
		pageTabRow(c, "threads-tabs", func() {
			for _, t := range []struct {
				key, label string
				tab        threadsViewTab
				n          int
			}{
				{"th-tab-all", "All", threadsTabAll, counts.all},
				{"th-tab-active", "Active", threadsTabActive, counts.active},
				{"th-tab-needs", "Needs You", threadsTabNeedsYou, counts.needsYou},
				{"th-tab-pinned", "Pinned", threadsTabPinned, counts.pinned},
				{"th-tab-archived", "Archived", threadsTabArchived, counts.archived},
			} {
				tab := t.tab
				pageTab(c, pageTabSpec{
					Key: t.key, Group: "threads", Label: t.label, Count: fmt.Sprintf("%d", t.n),
					Active: ts.ViewTab == tab, OnClick: func() { ts.ViewTab = tab },
				})
			}
		})

		// BulkBar appears whenever 1+ threads are selected
		selectedIDs := selectedThreadIDs(filtered, ts.Selected)
		if len(selectedIDs) > 0 {
			renderThreadsBulkBar(c, st, ts, selectedIDs, filtered)
		}

		if len(filtered) == 0 {
			renderThreadsEmpty(c, st, ts)
			return
		}

		allSelected := len(selectedIDs) == len(filtered)
		listHeader(c, "th-list-hdr", "th-select-all", fmt.Sprintf("%d threads", len(filtered)), func() {
			if allSelected {
				clear(ts.Selected)
			} else {
				for _, th := range filtered {
					ts.Selected[th.ID] = true
				}
			}
		}, allSelected, func() {
			columnTitle(c, "Project / Branch", colWhere)
			columnTitle(c, "Changes", colDiff)
			columnTitle(c, "Model", colModel)
			columnTitle(c, "Updated", colDate)
		})

		anySelected := len(selectedIDs) > 0
		pageList(c, "th-list-scroll", &ts.Scroll).Children(func() {
			switch ts.Grouping {
			case 1:
				renderThreadsDirByProject(c, st, ts, filtered, anySelected)
			case 2:
				renderThreadsDirByFolder(c, st, ts, filtered, anySelected)
			default:
				renderThreadGroup(c, st, ts, "flat", "", "Threads", filtered, anySelected)
			}
		})
	})
	return root
}

// renderThreadsEmpty explains an empty directory: no threads at all, or none
// that match the current view and filters.
func renderThreadsEmpty(c *ui.Context, st *state.AppState, ts *threadsPageState) {
	filteredOut := len(st.Threads) > 0
	spec := theme.EmptyStateSpec{
		Icon:  "bubble.left.and.bubble.right",
		Title: "No threads yet",
		Body:  "A thread is one agent working on one task in a project. Start one and it shows up here.",
		Action: func() {
			primaryActionButton(c, "th-empty-new", "square.and.pencil", "New Thread", func() {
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
			subtleActionButton(c, "th-empty-reset", "xmark", "Clear Filters", false, func() {
				ts.ViewTab = threadsTabAll
				ts.Search = ""
				ts.ProjectFilter = ""
				ts.Provider = ""
				ts.TagFilter = ""
				ts.FolderFilter = ""
			})
			primaryActionButton(c, "th-empty-new", "square.and.pencil", "New Thread", func() {
				st.Navigate(state.Route{Kind: state.RouteNew})
			})
		}
		spec.Hints = spec.Hints[:1]
	}
	theme.EmptyStateWith(c, spec)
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
	out := make([]protocol.Thread, 0, len(threads))
	for _, th := range threads {
		switch ts.ViewTab {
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

		if ts.ProjectFilter != "" && th.ProjectID != ts.ProjectFilter {
			continue
		}
		if ts.Provider != "" && th.ProviderID != ts.Provider {
			continue
		}
		if ts.FolderFilter != "" && th.FolderID != ts.FolderFilter {
			continue
		}
		if ts.TagFilter != "" && !slices.Contains(th.Tags, ts.TagFilter) {
			continue
		}
		if !matchesQuery(ts.Search, th.Title, th.Code, th.Branch, th.ModelID, strings.Join(th.Tags, " ")) {
			continue
		}
		out = append(out, th)
	}
	return out
}

func selectedThreadIDs(visible []protocol.Thread, sel map[string]bool) []string {
	out := make([]string, 0)
	for _, th := range visible {
		if sel[th.ID] {
			out = append(out, th.ID)
		}
	}
	return out
}

func renderThreadFilterMenu(c *ui.Context, key, label, current string, build func(m *ui.Menu), display string) {
	pal := theme.Current(c)
	text := label
	if display != "" {
		text = label + ": " + display
	}
	variant := theme.ButtonGhost
	if current != "" {
		variant = theme.ButtonSecondary
	}
	btn := theme.ButtonFrame(c, key, variant, theme.SizeDefault, false).Label(text)
	btn.PopoverMenuButton(build, ui.PopoverMenuButtonOptions{
		At:   ui.AnchorBottomStart,
		Self: ui.AnchorTopStart,
	})
	btn.Children(func() {
		ui.Text(c, text).SingleLine()
		theme.Icon(c, "chevron.down", 10, pal.TextFaint)
	})
}

// bulkBar lays out the selection bar: the count and Clear on the left, the
// actions on the right.
func bulkBar(c *ui.Context, key, clearKey string, n int, onClear func(), actions func()) {
	pal := theme.Current(c)
	ui.Row(c.Key(key)).
		FillWidth().
		Height(theme.PageBarHeight).
		Padding(0, theme.Space16).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(theme.Space8).
		Background(pal.Card).
		Shrink(0).
		Children(func() {
			toolbarGroup(c, func() {
				theme.TonalChip(c, theme.ToneAccent, fmt.Sprintf("%d selected", n))
				ghostActionButton(c, clearKey, "xmark", "Clear", onClear)
			})
			ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Children(actions)
		})
	hairlineH(c)
}

func renderThreadsBulkBar(c *ui.Context, st *state.AppState, ts *threadsPageState, ids []string, visible []protocol.Thread) {
	bulkBar(c, "threads-bulk-bar", "bulk-clear", len(ids), func() { clear(ts.Selected) }, func() {
		subtleActionButton(c, "bulk-read", "checkmark", "Mark Read", false, func() {
			for _, id := range ids {
				if th, ok := st.FindThread(id); ok {
					th.UnreadCount = 0
				}
				tid := id
				runRPC(st, func(ctx context.Context) error { return st.Backend.MarkThreadRead(ctx, tid, false) }, nil)
			}
			st.PushToast(state.ToastInfo, "Marked read", fmt.Sprintf("Updated %d threads", len(ids)))
		})
		subtleActionButton(c, "bulk-unread", "circle.inset.filled", "Mark Unread", false, func() {
			for _, id := range ids {
				if th, ok := st.FindThread(id); ok && th.UnreadCount == 0 {
					th.UnreadCount = 1
				}
				tid := id
				runRPC(st, func(ctx context.Context) error { return st.Backend.MarkThreadRead(ctx, tid, true) }, nil)
			}
		})
		subtleActionButton(c, "bulk-settle", "checkmark", "Settle", false, func() {
			for _, id := range ids {
				if th, ok := st.FindThread(id); ok {
					th.Settled = true
				}
				tid := id
				runRPC(st, func(ctx context.Context) error { return st.Backend.SettleThread(ctx, tid, true) }, nil)
			}
			clear(ts.Selected)
		})
		subtleActionButton(c, "bulk-archive", "tray.full", "Archive", false, func() {
			for _, id := range ids {
				if th, ok := st.FindThread(id); ok {
					th.Archived = true
				}
				tid := id
				runRPC(st, func(ctx context.Context) error { return st.Backend.ArchiveThread(ctx, tid, true) }, nil)
			}
			clear(ts.Selected)
			st.PushToast(state.ToastInfo, "Archived threads", fmt.Sprintf("Archived %d threads", len(ids)))
		})

		// Add Tag popover menu
		tagBtn := subtleActionButton(c, "bulk-tag", "tag", "Add Tag", false, nil)
		tagBtn.PopoverMenuButton(func(m *ui.Menu) {
			if len(st.Tags) == 0 {
				m.Item("No tags defined").Disabled(true)
				return
			}
			for _, tg := range st.Tags {
				tag := tg
				if m.Item(tag.Name).Chosen() {
					for _, id := range ids {
						if th, ok := st.FindThread(id); ok && !slices.Contains(th.Tags, tag.Name) {
							th.Tags = append(th.Tags, tag.Name)
						}
						tid := id
						runRPC(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodTagAssign, protocol.TagThreadParams{TagID: tag.ID, ThreadID: tid}, nil)
						}, nil)
					}
					st.PushToast(state.ToastSuccess, "Tag added", fmt.Sprintf("Tagged %d threads with %s", len(ids), tag.Name))
				}
			}
		}, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomEnd, Self: ui.AnchorTopEnd})

		// Move to Folder popover menu
		fldBtn := subtleActionButton(c, "bulk-folder", "folder", "Move to Folder", false, nil)
		fldBtn.PopoverMenuButton(func(m *ui.Menu) {
			if m.Item("Unfiled").Chosen() {
				for _, id := range ids {
					var prevFolder string
					if th, ok := st.FindThread(id); ok {
						prevFolder = th.FolderID
						th.FolderID = ""
					}
					tid := id
					runRPC(st, func(ctx context.Context) error {
						if prevFolder != "" {
							if err := st.Backend.Call(ctx, protocol.MethodFolderUnassign, protocol.FolderThreadParams{
								FolderID: prevFolder,
								ThreadID: tid,
							}, nil); err != nil {
								empty := ""
								_, uerr := st.Backend.UpdateThread(ctx, protocol.ThreadUpdateParams{
									ID:       tid,
									FolderID: &empty,
								})
								if uerr != nil {
									return err
								}
							}
							return nil
						}
						empty := ""
						_, err := st.Backend.UpdateThread(ctx, protocol.ThreadUpdateParams{
							ID:       tid,
							FolderID: &empty,
						})
						return err
					}, nil)
				}
				st.PushToast(state.ToastSuccess, "Removed from folder", fmt.Sprintf("Moved %d threads to Unfiled", len(ids)))
			}
			for _, fld := range st.Folders {
				f := fld
				if m.Item(f.Name).Chosen() {
					for _, id := range ids {
						if th, ok := st.FindThread(id); ok {
							th.FolderID = f.ID
						}
						tid := id
						runRPC(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodFolderAssign, protocol.FolderThreadParams{FolderID: f.ID, ThreadID: tid}, nil)
						}, nil)
					}
					st.PushToast(state.ToastSuccess, "Moved to folder", fmt.Sprintf("Moved %d threads to %s", len(ids), f.Name))
				}
			}
		}, ui.PopoverMenuButtonOptions{At: ui.AnchorBottomEnd, Self: ui.AnchorTopEnd})

		subtleActionButton(c, "bulk-delete", "trash", "Delete", true, func() {
			toDelete := append([]string(nil), ids...)
			st.Modal = &state.ModalState{
				Kind:         "confirm",
				Title:        fmt.Sprintf("Delete %d thread(s)?", len(toDelete)),
				Body:         "This removes the selected local thread records permanently.",
				ConfirmLabel: "Delete",
				Danger:       true,
				OnConfirm: func() {
					delSet := make(map[string]bool, len(toDelete))
					for _, id := range toDelete {
						delSet[id] = true
						tid := id
						runRPC(st, func(ctx context.Context) error { return st.Backend.DeleteThread(ctx, tid) }, nil)
					}
					st.Threads = slices.DeleteFunc(st.Threads, func(th protocol.Thread) bool { return delSet[th.ID] })
					clear(ts.Selected)
					st.PushToast(state.ToastInfo, "Deleted threads", fmt.Sprintf("Removed %d threads", len(toDelete)))
				},
			}
		})
	})
}

func renderThreadsDirByProject(c *ui.Context, st *state.AppState, ts *threadsPageState, threads []protocol.Thread, anySelected bool) {
	byProj := make(map[string][]protocol.Thread)
	for _, th := range threads {
		byProj[th.ProjectID] = append(byProj[th.ProjectID], th)
	}
	for _, pr := range st.Projects {
		if list := byProj[pr.ID]; len(list) > 0 {
			renderThreadGroup(c, st, ts, "proj", "-"+pr.ID, pr.Name, list, anySelected)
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
		renderThreadGroup(c, st, ts, "proj", "-scratch", "Scratch", scratch, anySelected)
	}
}

func renderThreadsDirByFolder(c *ui.Context, st *state.AppState, ts *threadsPageState, threads []protocol.Thread, anySelected bool) {
	byFld := make(map[string][]protocol.Thread)
	for _, th := range threads {
		byFld[th.FolderID] = append(byFld[th.FolderID], th)
	}
	for _, fld := range st.Folders {
		if list := byFld[fld.ID]; len(list) > 0 {
			renderThreadGroup(c, st, ts, "fld", "-"+fld.ID, fld.Name, list, anySelected)
		}
	}
	if unfiled := byFld[""]; len(unfiled) > 0 {
		renderThreadGroup(c, st, ts, "fld", "-unfiled", "Unfiled", unfiled, anySelected)
	}
}

// renderThreadGroup builds one group: a section label and its rows, keyed
// th-<kind>-grp<suffix>, th-<kind>-hdr<suffix> and th-<kind>-rows<suffix>.
func renderThreadGroup(c *ui.Context, st *state.AppState, ts *threadsPageState, kind, suffix, title string, list []protocol.Thread, anySelected bool) {
	ui.Column(c.Key("th-" + kind + "-grp" + suffix)).FillWidth().Children(func() {
		if kind != "flat" {
			groupLabel(c, "th-"+kind+"-hdr"+suffix, title, len(list), ui.Color{})
		}
		ui.Column(c.Key("th-" + kind + "-rows" + suffix)).FillWidth().Children(func() {
			for _, th := range list {
				renderThreadDirectoryRow(c, st, ts, th, anySelected)
			}
		})
	})
}

// threadStatusGlyph builds the 16px leading status column of a thread row.
func threadStatusGlyph(c *ui.Context, th protocol.Thread) {
	pal := theme.Current(c)
	ui.Row(c).Size(theme.IconRow, theme.IconRow).Center().Shrink(0).Children(func() {
		switch {
		case th.Status == protocol.ThreadStatusWorking:
			theme.Spinner(c, 12, pal.Accent)
		case th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting:
			theme.Dot(c, pal.Tone(theme.ToneWarning).Solid)
		case th.Status == protocol.ThreadStatusError:
			theme.Dot(c, pal.Tone(theme.ToneDanger).Solid)
		case th.Settled:
			theme.Icon(c, "checkmark", 12, pal.Tone(theme.ToneSuccess).Solid)
		case th.UnreadCount > 0:
			hollowDot(c, pal.TextMuted)
		default:
			hollowDot(c, pal.TextFaint)
		}
	})
}

func renderThreadDirectoryRow(c *ui.Context, st *state.AppState, ts *threadsPageState, th protocol.Thread, anySelected bool) {
	pal := theme.Current(c)
	checked := ts.Selected[th.ID]
	tid := th.ID

	row := theme.StyleListRow(
		ui.Row(c.Key("th-dir-row-"+tid)).FillWidth().Padding(0, theme.Space8).Gap(theme.Space8).AlignItems(ui.Center).Shrink(0),
		pal,
		theme.ListRowSpec{Height: theme.RowHeightPage, Selected: checked},
	)
	hovered := row.Hovered()

	row.Children(func() {
		rowCheck(c, "th-chk-"+tid, checked, hovered || anySelected, func() {
			if ts.Selected[tid] {
				delete(ts.Selected, tid)
			} else {
				ts.Selected[tid] = true
			}
		})

		title := th.Title
		if title == "" {
			title = "Untitled thread"
		}
		openBtn := ui.ButtonBase(c.Key("th-open-" + tid)).
			Grow(1).
			FillHeight().
			AlignItems(ui.Center).
			Gap(theme.Space8).
			Cursor(ui.CursorPointer).
			Label(th.Title)
		openBtn.OnClick(func() {
			st.OpenOrFocusThread(tid)
		})
		openBtn.Children(func() {
			threadStatusGlyph(c, th)
			codeCell(c, th.Code)
			t := rowTitle(c, title)
			if th.UnreadCount == 0 && th.Settled {
				t.TextColor(pal.TextSecondary)
			}
			switch {
			case th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting:
				theme.TonalChip(c, theme.ToneWarning, "Needs You")
			case th.Status == protocol.ThreadStatusError:
				theme.TonalChip(c, theme.ToneDanger, "Error")
			}
			if th.Pinned {
				theme.Icon(c, "pin", 12, pal.TextMuted)
			}
			for _, tg := range th.Tags {
				theme.DotChip(c, threadTagColor(st, tg, pal), tg)
			}
			ui.Box(c).Grow(1)

			where := threadProjectLabel(st, th.ProjectID)
			if th.Branch != "" {
				where += " · " + th.Branch
			}
			// The branch gives way first, so the folder always shows.
			ui.Row(c).Width(colWhere).Justify(ui.End).AlignItems(ui.Center).Gap(theme.Space4).Shrink(0).Children(func() {
				theme.Small.Apply(ui.Text(c, where)).TextColor(pal.TextMuted).SingleLine().Shrink(1)
				if th.FolderID != "" {
					theme.Small.Apply(ui.Text(c, "· "+folderName(st, th.FolderID))).TextColor(pal.TextMuted).SingleLine().MaxWidth(colWhere / 2).Shrink(0)
				}
			})
			ui.Row(c).Width(colDiff).Justify(ui.End).Shrink(0).Children(func() {
				if th.DiffStat != nil && (th.DiffStat.Additions > 0 || th.DiffStat.Deletions > 0) {
					diffStat(c, th.DiffStat.Additions, th.DiffStat.Deletions)
				}
			})
			cell(c, theme.Small, th.ModelID, pal.TextMuted, colModel)
			dateCell(c, th.UpdatedAt)
		})
	})
}

// threadTagColor returns the tag's own color, or the info hue.
func threadTagColor(st *state.AppState, name string, pal theme.Palette) ui.Color {
	for _, tg := range st.Tags {
		if tg.Name == name || tg.ID == name {
			return parseColorOr(tg.Color, pal.Info)
		}
	}
	return pal.Info
}

func renderCheckToggle(c *ui.Context, key string, checked bool, onToggle func()) {
	checkToggle(c, key, checked, onToggle)
}

// checkToggle builds a 16px check box: accent when checked, a strong edge
// otherwise.
func checkToggle(c *ui.Context, key string, checked bool, onToggle func()) ui.Element {
	pal := theme.Current(c)
	box := ui.ButtonBase(c.Key(key)).
		Size(16, 16).
		Center().
		Radius(theme.KbdRadius).
		Shrink(0).
		Cursor(ui.CursorPointer).
		Label("Toggle selection").
		Transition(theme.HoverFade)
	switch {
	case checked:
		box.Background(pal.Accent).Border(theme.HairlineWidth, pal.Accent)
	case box.Hovered():
		box.Background(pal.Hover).Border(theme.HairlineWidth, pal.TextMuted)
	default:
		box.Background(ui.Transparent).Border(theme.HairlineWidth, pal.BorderStrong)
	}
	if onToggle != nil {
		box.OnClick(onToggle)
	}
	return box.Children(func() {
		if checked {
			theme.Icon(c, "checkmark", 10, pal.AccentText)
		}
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
