package pages

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/hostplace"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/threads"
)

type threadsPageState struct {
	*threads.State
	Scroll   *ui.ScrollState
	SearchEl ui.Element
}

func newThreadsPageState() threadsPageState {
	return threadsPageState{State: threads.New(), Scroll: ui.NewScrollState()}
}

// RenderThreads renders Nova's full-page Threads directory with saved views,
// rich filters, grouping modes, multi-select checkboxes, and BulkBar actions.
func (p *Pages) RenderThreads(st *state.AppState) ui.Element {
	p.forHub(st)
	ts := &p.Threads
	if ts.State == nil {
		*ts = newThreadsPageState()
	}
	pal := pagePalette(st)

	ts.KeepFilters(st)
	ts.FollowArchived(st)

	filtered := ui.NewMemoFunc(func() []protocol.Thread {
		st.Track(state.DomainThreads, state.DomainData)
		return ts.Shown(st)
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

					ui.Show(ts.Filtering, func() {
						ghostActionButton("th-flt-clear", "xmark", "Reset", ts.ClearFilters)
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
		counts := ui.NewMemo(func() threads.Counts {
			st.Track(state.DomainThreads)
			return threads.Count(st)
		})
		pageTabRow("threads-tabs", pal, func() {
			for _, t := range []struct {
				key, label string
				tab        threads.View
				count      func(threads.Counts) int
			}{
				{"th-tab-all", "All", threads.ViewAll, func(c threads.Counts) int { return c.All }},
				{"th-tab-active", "Active", threads.ViewActive, func(c threads.Counts) int { return c.Active }},
				{"th-tab-needs", "Needs You", threads.ViewNeedsYou, func(c threads.Counts) int { return c.NeedsYou }},
				{"th-tab-pinned", "Pinned", threads.ViewPinned, func(c threads.Counts) int { return c.Pinned }},
				{"th-tab-archived", "Archived", threads.ViewArchived, func(c threads.Counts) int { return c.Archived }},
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
			return ts.SelectedOf(filtered.Get())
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

			ui.Show(func() bool {
				st.Track(state.DomainThreads)
				return ts.ViewTab.Get() == threads.ViewArchived && st.Archived.Err != nil
			}, func() {
				ui.Row().Key("th-archived-problem").Style(s.Width(s.Fill), s.Padding(theme.Space8, theme.Space16), s.Gap(theme.Space8), s.Align(s.Center), s.NoShrink(true)).Children(func() {
					theme.Icon("exclamationmark.triangle", theme.IconControl, s.Palette.Warning)
					theme.Small.Apply(ui.Text(func() string {
						st.Track(state.DomainThreads)
						if st.Archived.Err == nil {
							return ""
						}
						return "This list may be out of date. " + st.Archived.Err.Error()
					})).Style(s.TextColor(func() s.Color { return pal.Get().TextSecondary }), s.Grow(1), s.MinWidth(0), s.MaxLines(2))
					subtleActionButton("th-archived-again", "arrow.clockwise", "Try Again", false, st.LoadArchivedThreads)
				})
			})

			pageList("th-list-scroll", ts.Scroll).Children(func() {
				ui.Dynamic(func() {
					list := filtered.Get()
					narrow := compact.Get()
					for _, g := range ts.Groups(st, list) {
						kind, suffix := "flat", ""
						switch ts.Grouping.Get() {
						case threads.ByProject:
							kind, suffix = "proj", "-"+cmp.Or(g.ID, "scratch")
						case threads.ByFolder:
							kind, suffix = "fld", "-"+cmp.Or(g.ID, "unfiled")
						}
						renderThreadGroup(st, ts, kind, suffix, g.Title, g.Threads, anySelected.Get, pal, narrow)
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
	type shown struct {
		filteredOut, loading bool
		problem              string
	}
	ui.DynamicOn(func() shown {
		st.Track(state.DomainThreads)
		a, v := st.Archived, shown{filteredOut: len(st.Threads) > 0 || len(st.Archived.List) > 0}
		if ts.ViewTab.Get() == threads.ViewArchived {
			if v.loading = a.Loading && !a.Loaded; !a.Loading && a.Err != nil {
				v.problem = a.Err.Error()
			}
		}
		return v
	}, func(v shown) {
		if v.loading {
			theme.EmptyStateWith(theme.EmptyStateSpec{Icon: "tray.full", Title: "Loading archived threads…"})
			return
		}
		if v.problem != "" {
			theme.EmptyStateWith(theme.EmptyStateSpec{
				Icon: "exclamationmark.triangle", Title: "Couldn't load the archived threads", Body: v.problem,
				Action: func() {
					primaryActionButton("th-archived-retry", "arrow.clockwise", "Try Again", st.LoadArchivedThreads)
				},
			})
			return
		}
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
		if v.filteredOut {
			spec.Icon = "magnifyingglass"
			spec.Title = "No threads match"
			spec.Body = "Nothing in this view matches the search and filters. Clear them to see every thread."
			spec.Action = func() {
				subtleActionButton("th-empty-reset", "xmark", "Clear Filters", false, func() {
					ts.ViewTab.Set(threads.ViewAll)
					ts.ClearFilters()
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

func renderFilterMenu(key, label string, active func() bool, build func(m *ui.Menu), display func() string, pal *ui.Memo[theme.Palette]) ui.Element {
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
	return btn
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

func renderThreadsBulkBar(st *state.AppState, ts *threadsPageState, selectedIDs *ui.Memo[[]string], pal *ui.Memo[theme.Palette]) {
	bulkBar("threads-bulk-bar", "bulk-clear", func() int { return len(selectedIDs.Get()) }, func() { ts.Selected.Clear() }, func() {
		subtleActionButton("bulk-read", "checkmark", "Mark Read", false, func() { threads.MarkRead(st, selectedIDs.Peek()) })
		subtleActionButton("bulk-unread", "circle.inset.filled", "Mark Unread", false, func() { threads.MarkUnread(st, selectedIDs.Peek()) })
		ui.Show(func() bool { return ts.ViewTab.Get() == threads.ViewArchived }, func() {
			subtleActionButton("bulk-unarchive", "tray.full", "Unarchive", false, func() {
				ids := selectedIDs.Peek()
				ts.Selected.Clear()
				threads.Archive(st, ids, false)
			})
		}, func() {
			subtleActionButton("bulk-settle", "checkmark", "Settle", false, func() {
				ids := selectedIDs.Peek()
				ts.Selected.Clear()
				threads.Settle(st, ids)
			})
			subtleActionButton("bulk-archive", "tray.full", "Archive", false, func() {
				ids := selectedIDs.Peek()
				ts.Selected.Clear()
				threads.Archive(st, ids, true)
			})
		})

		// Add Tag popover menu
		tagBtn := subtleActionButton("bulk-tag", "tag", "Add Tag", false, nil)
		tagBtn.PopoverMenuButton(func(m *ui.Menu) {
			if len(st.Tags) == 0 {
				m.Item("No tags defined").Disabled(true)
				return
			}
			for _, tag := range st.Tags {
				m.Item(tag.Name).OnClick(func() { threads.AddTag(st, selectedIDs.Peek(), tag) })
			}
		}, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: s.End}})

		// Move to Folder popover menu
		fldBtn := subtleActionButton("bulk-folder", "folder", "Move to Folder", false, nil)
		fldBtn.PopoverMenuButton(func(m *ui.Menu) {
			m.Item("Unfiled").OnClick(func() { threads.Unfile(st, selectedIDs.Peek()) })
			for _, f := range st.Folders {
				m.Item(f.Name).OnClick(func() { threads.MoveToFolder(st, selectedIDs.Peek(), f) })
			}
		}, ui.PopoverMenuButtonOptions{Placement: ui.Placement{Align: s.End}})

		subtleActionButton("bulk-delete", "trash", "Delete", true, func() {
			threads.ConfirmDelete(st, selectedIDs.Peek(), func() { ts.Selected.Clear() })
		})
	}, pal)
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
		case th.AtWork():
			theme.Activity(14, th.Status != protocol.ThreadStatusBackground)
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
			s.Height(recordHeight(narrow)), s.Radius(theme.RowRadius), theme.RowFade,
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
			Label(hostplace.RowLabel(st, th, title))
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
				case th.Status == protocol.ThreadStatusBackground:
					theme.TonalChip(theme.ToneInfo, state.BackgroundLabel)
				}
				hostplace.StatusMark(st, th)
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
			theme.RowFade,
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
