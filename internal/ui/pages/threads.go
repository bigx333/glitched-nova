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
	pal := theme.Current(c)
	tk := novaStyle(pal)
	ts := &p.Threads
	if ts.Selected == nil {
		ts.Selected = make(map[string]bool)
	}
	// Clear a project filter whose project was removed.
	if ts.ProjectFilter != "" && !slices.ContainsFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == ts.ProjectFilter }) {
		ts.ProjectFilter = ""
	}

	root := pageShell(c, "page-threads")
	root.Children(func() {
		// Top toolbar: Saved view tabs + Grouping segmented + New Thread CTA
		pageToolbar(c, "threads-toolbar", func() {
			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
				counts := countThreadsByTab(st.Threads)
				filterChip(c, "th-tab-all", "All", counts.all, ts.ViewTab == threadsTabAll, func() {
					ts.ViewTab = threadsTabAll
				})
				filterChip(c, "th-tab-active", "Active", counts.active, ts.ViewTab == threadsTabActive, func() {
					ts.ViewTab = threadsTabActive
				})
				filterChip(c, "th-tab-needs", "Needs You", counts.needsYou, ts.ViewTab == threadsTabNeedsYou, func() {
					ts.ViewTab = threadsTabNeedsYou
				})
				filterChip(c, "th-tab-pinned", "Pinned", counts.pinned, ts.ViewTab == threadsTabPinned, func() {
					ts.ViewTab = threadsTabPinned
				})
				filterChip(c, "th-tab-archived", "Archived", counts.archived, ts.ViewTab == threadsTabArchived, func() {
					ts.ViewTab = threadsTabArchived
				})
			})

			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				ui.Segmented(c.Key("th-grouping"), &ts.Grouping, "Flat", "Projects", "Folders").
					Label("Group threads")
				primaryActionButton(c, "th-new-btn", "square.and.pencil", "New Thread", func() {
					st.Navigate(state.Route{Kind: state.RouteNew})
				})
			})
		})

		// Filter bar: Search + Project + Provider + Tag + Folder + Clear
		ui.Row(c.Key("threads-filters")).
			FillWidth().
			Padding(8, 16).
			AlignItems(ui.Center).
			Gap(8).
			Background(pal.Panel).
			Shrink(0).
			Children(func() {
				ui.TextInput(c.Key("th-search"), &ts.Search).
					Bind(&ts.SearchHandle).
					Placeholder("Search threads by title, code, branch...").
					Width(260).
					Height(30).
					Padding(0, 10)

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
					subtleActionButton(c, "th-flt-clear", "xmark", "Reset", false, func() {
						ts.Search = ""
						ts.ProjectFilter = ""
						ts.Provider = ""
						ts.TagFilter = ""
						ts.FolderFilter = ""
					})
				}
			})
		hairlineH(c, tk)

		filtered := filterThreads(st.Threads, ts)

		// BulkBar appears whenever 1+ threads are selected
		selectedIDs := selectedThreadIDs(filtered, ts.Selected)
		if len(selectedIDs) > 0 {
			renderThreadsBulkBar(c, st, ts, selectedIDs, filtered)
			hairlineH(c, tk)
		}

		// Main scrollable list
		if len(filtered) == 0 {
			theme.EmptyState(c, "tray.full", "No threads match", "Adjust your filters or start a new local agent thread.", func() {
				primaryActionButton(c, "th-empty-new", "square.and.pencil", "New Thread", func() {
					st.Navigate(state.Route{Kind: state.RouteNew})
				})
			})
			return
		}

		// Column header with select-all toggle
		allSelected := len(selectedIDs) == len(filtered) && len(filtered) > 0
		ui.Row(c.Key("th-list-hdr")).
			FillWidth().
			Height(32).
			Padding(0, 16).
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Background(pal.Panel).
			Shrink(0).
			Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(10).Children(func() {
					renderCheckToggle(c, "th-select-all", allSelected, func() {
						if allSelected {
							clear(ts.Selected)
						} else {
							for _, th := range filtered {
								ts.Selected[th.ID] = true
							}
						}
					})
					ui.Textf(c, "%d threads", len(filtered)).FontSize(12).FontWeight(500).TextColor(tk.Muted2).FontFeatures("tnum")
				})
				ui.Row(c).AlignItems(ui.Center).Gap(20).Children(func() {
					ui.Text(c, "Project / Branch").FontSize(11.5).TextColor(tk.Muted3)
					ui.Text(c, "Model").FontSize(11.5).TextColor(tk.Muted3)
					ui.Text(c, "Updated").FontSize(11.5).TextColor(tk.Muted3)
				})
			})
		hairlineH(c, tk)

		ui.Scroll(c.Key("th-list-scroll")).
			TrackScroll(&ts.Scroll).
			Grow(1).
			FillWidth().
			Padding(12, 16, 20, 16).
			Gap(12).
			Children(func() {
				switch ts.Grouping {
				case 1:
					renderThreadsDirByProject(c, st, ts, filtered)
				case 2:
					renderThreadsDirByFolder(c, st, ts, filtered)
				default:
					ui.Column(c.Key("th-flat-grp")).FillWidth().Gap(4).Children(func() {
						sectionGroupBar(c, "th-flat-hdr", "Threads", len(filtered), ui.Color{}, nil)
						ui.Column(c.Key("th-flat-rows")).FillWidth().Dividers(0.5, tk.Border1).Children(func() {
							for _, th := range filtered {
								renderThreadDirectoryRow(c, st, ts, th)
							}
						})
					})
				}
			})
	})

	return root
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
	tk := novaStyle(pal)
	text := label
	if display != "" {
		text = label + ": " + display
	}
	btn := ui.ButtonBase(c.Key(key)).
		Height(28).
		Padding(0, 9).
		Radius(novaRadiusControl).
		AlignItems(ui.Center).
		Gap(5).
		Shrink(0).
		Background(tk.Card).
		Border(0.5, tk.Border2).
		Label(text)
	if current != "" {
		btn.Border(0.5, pal.Accent.Alpha(0.55)).Background(pal.AccentSoft)
	} else if btn.Hovered() {
		btn.Background(tk.CardHover)
	}
	btn.PopoverMenuButton(build, ui.PopoverMenuButtonOptions{
		At:   ui.AnchorBottomStart,
		Self: ui.AnchorTopStart,
	})
	btn.Children(func() {
		fg := pal.Text
		if current != "" {
			fg = tk.PrimaryInk
		}
		ui.Text(c, text).FontSize(12).FontWeight(500).TextColor(fg).SingleLine()
		theme.Icon(c, "chevron.down", 10, tk.Muted3)
	})
}

func renderThreadsBulkBar(c *ui.Context, st *state.AppState, ts *threadsPageState, ids []string, visible []protocol.Thread) {
	pal := theme.Current(c)
	ui.Row(c.Key("threads-bulk-bar")).
		FillWidth().
		Padding(8, 16).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(8).
		Background(pal.AccentSoft).
		Shrink(0).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				theme.Badge(c, fmt.Sprintf("%d selected", len(ids)), pal.Accent, pal.Panel)
				subtleActionButton(c, "bulk-clear", "xmark", "Clear", false, func() {
					clear(ts.Selected)
				})
			})

			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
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
		})
}

func renderThreadsDirByProject(c *ui.Context, st *state.AppState, ts *threadsPageState, threads []protocol.Thread) {
	tk := novaStyle(theme.Current(c))
	byProj := make(map[string][]protocol.Thread)
	for _, th := range threads {
		byProj[th.ProjectID] = append(byProj[th.ProjectID], th)
	}
	for _, pr := range st.Projects {
		list := byProj[pr.ID]
		if len(list) == 0 {
			continue
		}
		ui.Column(c.Key("th-proj-grp-"+pr.ID)).FillWidth().Gap(4).Children(func() {
			sectionGroupBar(c, "th-proj-hdr-"+pr.ID, pr.Name, len(list), ui.Color{}, nil)
			ui.Column(c.Key("th-proj-rows-"+pr.ID)).FillWidth().Dividers(0.5, tk.Border1).Children(func() {
				for _, th := range list {
					renderThreadDirectoryRow(c, st, ts, th)
				}
			})
		})
		delete(byProj, pr.ID)
	}
	// Threads of removed projects fall back to Scratch, in incoming order.
	var scratch []protocol.Thread
	for _, th := range threads {
		if !slices.ContainsFunc(st.Projects, func(p protocol.Project) bool { return p.ID == th.ProjectID }) {
			scratch = append(scratch, th)
		}
	}
	if len(scratch) > 0 {
		ui.Column(c.Key("th-proj-grp-scratch")).FillWidth().Gap(4).Children(func() {
			sectionGroupBar(c, "th-proj-hdr-scratch", "Scratch", len(scratch), ui.Color{}, nil)
			ui.Column(c.Key("th-proj-rows-scratch")).FillWidth().Dividers(0.5, tk.Border1).Children(func() {
				for _, th := range scratch {
					renderThreadDirectoryRow(c, st, ts, th)
				}
			})
		})
	}
}

func renderThreadsDirByFolder(c *ui.Context, st *state.AppState, ts *threadsPageState, threads []protocol.Thread) {
	tk := novaStyle(theme.Current(c))
	byFld := make(map[string][]protocol.Thread)
	for _, th := range threads {
		byFld[th.FolderID] = append(byFld[th.FolderID], th)
	}
	for _, fld := range st.Folders {
		list := byFld[fld.ID]
		if len(list) == 0 {
			continue
		}
		ui.Column(c.Key("th-fld-grp-"+fld.ID)).FillWidth().Gap(4).Children(func() {
			sectionGroupBar(c, "th-fld-hdr-"+fld.ID, fld.Name, len(list), ui.Color{}, nil)
			ui.Column(c.Key("th-fld-rows-"+fld.ID)).FillWidth().Dividers(0.5, tk.Border1).Children(func() {
				for _, th := range list {
					renderThreadDirectoryRow(c, st, ts, th)
				}
			})
		})
		delete(byFld, fld.ID)
	}
	if unfiled := byFld[""]; len(unfiled) > 0 {
		ui.Column(c.Key("th-fld-grp-unfiled")).FillWidth().Gap(4).Children(func() {
			sectionGroupBar(c, "th-fld-hdr-unfiled", "Unfiled", len(unfiled), ui.Color{}, nil)
			ui.Column(c.Key("th-fld-rows-unfiled")).FillWidth().Dividers(0.5, tk.Border1).Children(func() {
				for _, th := range unfiled {
					renderThreadDirectoryRow(c, st, ts, th)
				}
			})
		})
	}
}

func renderThreadDirectoryRow(c *ui.Context, st *state.AppState, ts *threadsPageState, th protocol.Thread) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	checked := ts.Selected[th.ID]
	tid := th.ID

	// Nova 44px flat directory row with 6px hover fill (separated by 0.5px hairlines).
	row := ui.Row(c.Key("th-dir-row-"+tid)).
		FillWidth().
		MinHeight(44).
		Padding(6, 10).
		Radius(novaRadiusControl).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(10)

	if checked {
		row.Background(pal.AccentSoft)
	} else if row.Hovered() {
		row.Background(tk.Secondary)
	}

	row.Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(10).Grow(1).Children(func() {
			renderCheckToggle(c, "th-chk-"+tid, checked, func() {
				if ts.Selected[tid] {
					delete(ts.Selected, tid)
				} else {
					ts.Selected[tid] = true
				}
			})

			// Clickable thread title & status cluster
			openBtn := ui.ButtonBase(c.Key("th-open-"+tid)).
				Grow(1).
				AlignItems(ui.Center).
				Gap(8).
				Label(th.Title)
			openBtn.OnClick(func() {
				st.OpenOrFocusThread(tid)
			})
			openBtn.Children(func() {
				switch {
				case th.Status == protocol.ThreadStatusWorking:
					theme.Spinner(c, 13, tk.PrimaryInk)
				case th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting:
					theme.Pill(c, "exclamationmark.triangle", "Needs You", tk.WarningFg, pal.WarningSoft)
				case th.Status == protocol.ThreadStatusError:
					theme.Pill(c, "exclamationmark.triangle", "Error", tk.Destructive, pal.DangerSoft)
				case th.Settled:
					theme.Icon(c, "checkmark", 13, tk.Success)
				default:
					theme.Icon(c, "bubble.left.and.bubble.right", 13, tk.Muted2)
				}

				ui.Column(c).Grow(1).Gap(2).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
						title := th.Title
						if title == "" {
							title = "Untitled thread"
						}
						txt := ui.Text(c, title).FontSize(13).FontWeight(500).TextColor(pal.Text).SingleLine()
						if th.UnreadCount > 0 {
							txt.FontWeight(560)
						}
						if th.Code != "" {
							theme.Badge(c, th.Code, tk.Muted2, tk.Secondary)
						}
						if th.Pinned {
							theme.Icon(c, "pin", 11, tk.PrimaryInk)
						}
						for _, tg := range th.Tags {
							theme.Badge(c, tg, tk.Info, pal.InfoSoft)
						}
					})
					if th.Branch != "" || th.WorktreeMode != "" {
						meta := threadProjectLabel(st, th.ProjectID)
						if th.Branch != "" {
							meta += " · " + th.Branch
						}
						if th.FolderID != "" {
							meta += " · " + folderName(st, th.FolderID)
						}
						ui.Text(c, meta).FontSize(12).TextColor(tk.Muted2).SingleLine()
					}
				})
			})
		})

		ui.Row(c).AlignItems(ui.Center).Gap(10).Shrink(0).Children(func() {
			if th.DiffStat != nil && (th.DiffStat.Additions > 0 || th.DiffStat.Deletions > 0) {
				ui.Row(c).AlignItems(ui.Center).Gap(4).Children(func() {
					ui.Textf(c, "+%d", th.DiffStat.Additions).FontSize(12).Font("monospace").FontWeight(500).TextColor(tk.DiffAdd).FontFeatures("tnum")
					ui.Textf(c, "-%d", th.DiffStat.Deletions).FontSize(12).Font("monospace").FontWeight(500).TextColor(tk.DiffDel).FontFeatures("tnum")
				})
			}
			if th.ModelID != "" {
				theme.Badge(c, th.ModelID, tk.Muted1, tk.Secondary)
			}
			ui.Text(c, formatRelTime(th.UpdatedAt)).FontSize(12).TextColor(tk.Muted2).FontFeatures("tnum").SingleLine()
		})
	})
}

func renderCheckToggle(c *ui.Context, key string, checked bool, onToggle func()) {
	pal := theme.Current(c)
	box := ui.ButtonBase(c.Key(key)).
		Size(18, 18).
		Center().
		Radius(4).
		Shrink(0).
		Label("Toggle selection")
	if checked {
		box.Background(pal.Accent).Border(1, pal.Accent)
	} else {
		box.Background(pal.Panel).Border(1, pal.BorderStrong)
	}
	if onToggle != nil {
		box.OnClick(onToggle)
	}
	box.Children(func() {
		if checked {
			theme.Icon(c, "checkmark", 11, pal.AccentText)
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
