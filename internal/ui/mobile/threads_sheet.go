package mobile

import (
	"slices"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/threads"
)

// filtersOn is how many filters are set, without the search.
func (m *threadsUI) filtersOn() int {
	n := 0
	for _, f := range []*ui.Signal[string]{m.ProjectFilter, m.Provider, m.TagFilter, m.FolderFilter} {
		if f.Get() != "" {
			n++
		}
	}
	return n
}

// filterPage lists the grouping and the filters, each with a page of choices.
func filterPage(st *state.AppState, m *threadsUI) *pickPage {
	pg := &pickPage{title: "Filter threads"}
	// all is the choice that filters nothing.
	filter := func(key, title, icon, all string, cur *ui.Signal[string], choices func(add func(id, name string))) pickRow {
		rows := func() []pickRow {
			var out []pickRow
			add := func(id, name string) {
				out = append(out, pickRow{key: key + "-" + id, title: name, icon: icon, checked: cur.Get() == id, pick: func() { cur.Set(id) }})
			}
			add("", all)
			choices(add)
			return out
		}
		row := pickRow{key: key, title: title, icon: icon, more: &pickPage{title: title, back: pg, rows: rows}}
		for _, c := range rows() {
			if c.checked {
				row.value = c.title
			}
		}
		return row
	}
	pg.rows = func() []pickRow {
		groups := []string{"None", "Projects", "Folders"}
		group := &pickPage{title: "Group by", back: pg, rows: func() []pickRow {
			var out []pickRow
			for i, g := range groups {
				out = append(out, pickRow{key: "group-" + g, title: g, icon: "folder", checked: m.Grouping.Get() == i, pick: func() { m.Grouping.Set(i) }})
			}
			return out
		}}
		out := []pickRow{
			{key: "group", title: "Group by", icon: "folder", value: groups[m.Grouping.Get()], more: group},
			filter("project", "Project", "folder", "All projects", m.ProjectFilter, func(add func(id, name string)) {
				for _, pr := range st.Projects {
					add(pr.ID, nonEmpty(pr.Name, pr.RootPath))
				}
			}),
			filter("provider", "Provider", "sparkles", "All providers", m.Provider, func(add func(id, name string)) {
				for _, pr := range threads.Providers(st) {
					add(pr.ID, nonEmpty(pr.Name, pr.ID))
				}
			}),
			filter("tag", "Tag", "tag", "All tags", m.TagFilter, func(add func(id, name string)) {
				for _, tg := range st.Tags {
					add(tg.Name, tg.Name)
				}
			}),
			filter("folder", "Folder", "folder", "All folders", m.FolderFilter, func(add func(id, name string)) {
				for _, f := range st.Folders {
					add(f.ID, f.Name)
				}
			}),
		}
		if m.Filtering() {
			out = append(out, pickRow{key: "clear", title: "Clear filters", icon: "xmark", do: m.ClearFilters})
		}
		return out
	}
	return pg
}

// renderThreadsBar shows what can be done with the selected threads: archive
// them or bring them back, and the rest in the sheet.
func renderThreadsBar(st *state.AppState, m *threadsUI, picked func() []string) {
	// act ends the selection and then does it.
	act := func(do func(ids []string)) func() {
		return func() {
			mygo.Haptics.Selection()
			ids := picked()
			m.stop()
			do(ids)
		}
	}
	theme.Divider()
	ui.Row().Key("mobile-threads-bar").Style(style.Width(style.Fill), style.Padding(8, ScreenMargin), style.Gap(8), style.NoShrink(true)).Children(func() {
		button := func(key, label, access string, do func()) {
			ui.Box().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
				Button("mobile-threads-"+key, ButtonSpec{Variant: ButtonSecondary, Label: label, AccessLabel: access}).Style(style.Width(style.Fill)).OnClick(do)
			})
		}
		ui.DynamicOn(func() bool { return m.ViewTab.Get() == threads.ViewArchived }, func(archived bool) {
			if archived {
				button("unarchive", "Unarchive", "Unarchive selected", act(func(ids []string) { threads.Archive(st, ids, false) }))
			} else {
				button("archive", "Archive", "Archive selected", act(func(ids []string) { threads.Archive(st, ids, true) }))
			}
		})
		button("more", "More", "More for selected", func() { m.show(actionsPage(st, m, picked())) })
	})
}

// actionsPage lists what else can be done with the threads ids.
func actionsPage(st *state.AppState, m *threadsUI, ids []string) *pickPage {
	act := func(do func(ids []string)) func() {
		return func() {
			m.stop()
			do(ids)
		}
	}
	gone := func(what string) { st.PushToast(state.ToastInfo, "The "+what+" is gone", "Nothing was done.") }
	pg := &pickPage{title: countOf(len(ids), "thread"), acts: true}
	tags := &pickPage{title: "Add tag", acts: true, back: pg, rows: func() []pickRow {
		var out []pickRow
		for _, tg := range st.Tags {
			out = append(out, pickRow{key: "tag-" + tg.ID, title: tg.Name, icon: "tag", do: act(func(ids []string) {
				if i := slices.IndexFunc(st.Tags, func(t protocol.Tag) bool { return t.ID == tg.ID }); i >= 0 {
					threads.AddTag(st, ids, st.Tags[i])
				} else {
					gone("tag")
				}
			})})
		}
		return out
	}}
	folders := &pickPage{title: "Move to folder", acts: true, back: pg, rows: func() []pickRow {
		out := []pickRow{{key: "folder-", title: "Unfiled", icon: "folder", do: act(func(ids []string) { threads.Unfile(st, ids) })}}
		for _, f := range st.Folders {
			out = append(out, pickRow{key: "folder-" + f.ID, title: f.Name, icon: "folder", do: act(func(ids []string) {
				if i := slices.IndexFunc(st.Folders, func(cur protocol.Folder) bool { return cur.ID == f.ID }); i >= 0 {
					threads.MoveToFolder(st, ids, st.Folders[i])
				} else {
					gone("folder")
				}
			})})
		}
		return out
	}}
	pg.rows = func() []pickRow {
		out := []pickRow{
			{key: "read", title: "Mark read", icon: "checkmark", do: act(func(ids []string) { threads.MarkRead(st, ids) })},
			{key: "unread", title: "Mark unread", icon: "circle.inset.filled", do: act(func(ids []string) { threads.MarkUnread(st, ids) })},
		}
		if m.ViewTab.Get() != threads.ViewArchived {
			out = append(out, pickRow{key: "settle", title: "Mark settled", icon: "tray.full", do: act(func(ids []string) { threads.Settle(st, ids) })})
		}
		if len(st.Tags) > 0 {
			out = append(out, pickRow{key: "tag", title: "Add tag", icon: "tag", more: tags})
		}
		return append(out,
			pickRow{key: "folder", title: "Move to folder", icon: "folder", more: folders},
			pickRow{key: "delete", title: "Delete…", icon: "trash", do: func() { threads.ConfirmDelete(st, ids, m.stop) }},
		)
	}
	return pg
}

func renderPickSheet(st *state.AppState, m *threadsUI) {
	c := ui.Current()
	safe, window := c.SafeArea(), c.Size()
	Sheet(m.sheet, SheetSpec{
		DetentsFunc: func() []float32 {
			_ = st.Track(state.DomainThreads, state.DomainData)
			height := 20 + HitMin + 16 + sheetScrollBottom
			if pg := m.page.Get(); pg != nil {
				height += RowHeight * float32(len(pg.rows()))
			}
			return []float32{min((height+safe.Get().Bottom)/max(window.Get().Height, 1), 0.9)}
		},
		Label: "Threads",
	}, func() {
		ui.DynamicOn(m.page.Get, func(pg *pickPage) {
			if pg == nil {
				return
			}
			ui.Row().Style(style.Width(style.Fill), style.MinHeight(HitMin), style.Padding(0, ScreenMargin, 8, ScreenMargin), style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				if pg.back != nil {
					navIconButton("mobile-pick-back", "Back to "+pg.back.title, func() {
						theme.Icon("chevron.left", IconNav, style.Palette.Text)
					}).OnClick(func() { m.page.Set(pg.back) })
				}
				Label(SheetTitle, pg.title, style.Color{}).Style(style.Grow(1), style.Basis(0), style.SingleLine(true)).Role(ui.RoleHeading).Level(1)
			})
			ui.ScrollView().Key("mobile-pick-scroll").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
				sheetInset().Style(style.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
					ui.Dynamic(func() {
						_ = st.Track(state.DomainThreads, state.DomainData)
						Group(func() {
							for _, r := range pg.rows() {
								GroupRow("mobile-pick-"+r.key, GroupRowSpec{Leading: func() { IconTile(r.icon, nil) }, Title: r.title, Value: r.value, Checked: r.checked, Chevron: r.more != nil}).OnClick(func() {
									mygo.Haptics.Selection()
									switch {
									case r.more != nil:
										m.page.Set(r.more)
									case r.pick != nil:
										r.pick()
										m.page.Set(pg.back)
									default:
										m.sheet.Set(false)
										r.do()
									}
								})
							}
						})
					})
				})
			})
		})
	})
}
