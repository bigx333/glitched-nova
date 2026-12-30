package mobile

import (
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/memory"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const memoryPage = string(state.RouteMemory)

func init() {
	registerPage(phonePage{
		Key: memoryPage, Title: "Memory", Icon: "brain", Order: 30,
		Render:    renderMemoryPage,
		ItemTitle: func(*state.AppState, string) string { return "Memory topic" },
	})
}

// memoryUI is what the Memory page holds.
type memoryUI struct {
	*memory.State
	hubEpoch uint64
}

// memoryFor returns the page's state for the hub in use. What is being written
// outlives a switch to another one.
func (s *Shell) memoryFor(st *state.AppState) *memoryUI {
	epoch := st.HubEpoch()
	if s.memory == nil {
		s.memory = &memoryUI{State: memory.New(), hubEpoch: epoch}
	}
	if s.memory.hubEpoch != epoch {
		s.memory = &memoryUI{State: s.memory.OnlyDrafts(), hubEpoch: epoch}
	}
	return s.memory
}

// openMemoryLink opens the page if dest links to it.
func (s *Shell) openMemoryLink(dest string) bool {
	route, ok := state.ParseNovaEntityRoute(dest)
	if !ok || route.Kind != state.RouteMemory {
		return false
	}
	mygo.Haptics.Selection()
	s.openPage(memoryPage, "")
	return true
}

func renderMemoryPage(st *state.AppState, s *Shell, id string) {
	ui.DynamicOn(func() uint64 {
		_ = st.Track(state.DomainConnection, state.DomainData)
		return st.HubEpoch()
	}, func(uint64) {
		ms := s.memoryFor(st)
		ui.Watch(func() uint64 { return st.Track(state.DomainData) }, func(_, _ uint64) { ms.Keep(st) })
		if id != "" {
			renderMemoryTopic(st, s, ms, id)
		} else {
			renderMemoryList(st, s, ms)
		}
	})
}

// memoryRow is a topic in the list.
type memoryRow struct {
	id, title, text, meta string
	forgotten, edited     bool
	first, last           bool
}

func memoryRows(st *state.AppState, ms *memoryUI, c *ui.Context) []memoryRow {
	topics := ms.Filtered(st.MemoryTopics)
	out := make([]memoryRow, len(topics))
	for i, t := range topics {
		where := memory.ScopeLabel(t.Scope)
		if name := projectNameByID(st, t.ProjectID); name != "" && t.Scope != protocol.MemoryScopeUser {
			where += " · " + name
		}
		out[i] = memoryRow{
			id: t.ID, title: nonEmpty(t.Title, t.File), text: nonEmpty(t.Description, t.File), meta: where + " · " + shortAgo(c.Now(), t.UpdatedAt),
			forgotten: t.Forgotten, edited: ms.Edited(t.ID), first: i == 0, last: i == len(topics)-1,
		}
	}
	return out
}

func renderMemoryList(st *state.AppState, s *Shell, ms *memoryUI) {
	c := ui.Current()
	rows := ui.NewMemoFunc(func() []memoryRow {
		_ = st.Track(state.DomainData)
		return memoryRows(st, ms, c)
	}, slices.Equal)
	add := func() {
		mygo.Haptics.Selection()
		was := ms.SelectedID.Peek()
		if ms.NewTopic(st); ms.SelectedID.Peek() != was {
			s.openPage(memoryPage, ms.SelectedID.Peek())
		}
	}
	ui.Box().Key("mobile-memory").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(8, 0, 4, 0), style.Gap(4), style.NoShrink(true)).Children(func() {
				ui.Row().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin)).Children(func() {
					Field("mobile-memory-search", ms.Search, FieldSpec{
						Leading: func() {
							theme.Icon("magnifyingglass", IconRow, style.Palette.TextMuted).Style(style.NoShrink(true))
						},
						Trailing: func() {
							ui.Show(func() bool { return strings.TrimSpace(ms.Search.Get()) != "" }, func() {
								Button("mobile-memory-search-clear", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Clear", AccessLabel: "Clear search"}).
									OnClick(func() { ms.Search.Set("") })
							}, func() { ui.Box().Style(style.Width(10)) })
						},
					}).Placeholder("Search memory…").ReturnKey(ui.ReturnSearch).Label("Search memory")
				})
				ui.Dynamic(func() { renderMemoryChips(st, ms) })
				ui.Dynamic(func() {
					_ = st.Track(state.DomainConnection)
					if issuesOffline(st) && len(rows.Get()) > 0 {
						ui.Row().Style(style.Width(style.Fill), style.Padding(4, ScreenMargin)).Children(func() {
							Notice(theme.ToneWarning, "Not connected to the hub. This list may be out of date.")
						})
					}
				})
			})
			ui.Show(func() bool { return len(rows.Get()) > 0 }, func() {
				ui.Box().Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
					ui.List(rows.Get, func(r memoryRow) string { return r.id }, func(r memoryRow, _ ui.ListRow) {
						renderMemoryRow(r, func() { s.openPage(memoryPage, r.id) })
					}).Key("mobile-memory-scroll").TrackScroll(s.screenScroll(st)).
						Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(8, ScreenMargin, 96, ScreenMargin))
				})
			}, func() {
				ui.Dynamic(func() {
					_ = st.Track(state.DomainData, state.DomainConnection)
					renderMemoryEmpty(st, ms)
				})
			})
		})
		FloatingButton("New topic", strokeIcon(func(path *ui.Path, r ui.Rect) {
			cx, cy := r.X+r.W/2, r.Y+r.H/2
			path.MoveTo(cx-7, cy).LineTo(cx+7, cy)
			path.MoveTo(cx, cy-7).LineTo(cx, cy+7)
		})).Key("mobile-memory-fab").Style(style.Position(style.Absolute), style.Right(16), style.Bottom(16)).OnClick(add)
	})
}

func renderMemoryChips(st *state.AppState, ms *memoryUI) {
	_ = st.Track(state.DomainData)
	forgotten, cur := ms.ShowForgotten.Get(), ms.ScopeFilter.Get()
	edgeScroll(ui.ScrollView().Key("mobile-memory-scopes").Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill)), ScreenMargin, 8, func() {
		for _, sc := range []protocol.MemoryScope{"", protocol.MemoryScopeUser, protocol.MemoryScopeProjectUser, protocol.MemoryScopeProject} {
			name := "All"
			if sc != "" {
				name = memory.ScopeLabel(sc)
			}
			n := strconv.Itoa(memory.Count(st.MemoryTopics, string(sc), forgotten))
			ChoiceChip("memory-scope-"+string(sc), ChoiceChipSpec{Label: name + " " + n, Selected: string(sc) == cur, AccessLabel: "Show " + name + ", " + n}).OnClick(func() {
				mygo.Haptics.Selection()
				ms.ScopeFilter.Set(string(sc))
			})
		}
		ChoiceChip("memory-forgotten", ChoiceChipSpec{Label: "Show forgotten", Selected: forgotten}).OnClick(func() {
			mygo.Haptics.Selection()
			ms.ShowForgotten.Set(!forgotten)
		})
	})
}

func renderMemoryEmpty(st *state.AppState, ms *memoryUI) {
	switch {
	case len(st.MemoryTopics) > 0:
		EmptyState(theme.EmptyStateSpec{Icon: "magnifyingglass", Title: "No topics here", Body: "Nothing in this view matches.", Action: func() {
			Button("mobile-memory-reset", ButtonSpec{Variant: ButtonSecondary, Label: "Show all topics"}).OnClick(func() {
				ms.Search.Set("")
				ms.ScopeFilter.Set("")
				ms.ShowForgotten.Set(true)
			})
		}})
	case issuesOffline(st):
		EmptyState(theme.EmptyStateSpec{Icon: "exclamationmark.triangle", Title: "Not connected to the hub", Body: "The topics appear once the app reaches the hub again."})
	default:
		EmptyState(theme.EmptyStateSpec{Icon: "brain", Title: "No memory topics", Body: "Memory holds what agents should keep in mind across threads. Add a topic, or let Nova save preferences from a thread."})
	}
}

func renderMemoryRow(r memoryRow, open func()) {
	cardRow(ui.Column(), r.first, r.last).Children(func() {
		if !r.first {
			theme.Divider().Style(style.Margin(0, 0, 0, ScreenMargin))
		}
		label := r.title + ", " + r.text + ", " + r.meta
		var chips []theme.ChipSpec
		if r.forgotten {
			chips = append(chips, theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneWarning, Label: "Forgotten"})
		}
		if r.edited {
			chips = append(chips, theme.ChipSpec{Kind: theme.ChipTonal, Tone: theme.ToneInfo, Label: "Not saved"})
		}
		for _, chip := range chips {
			label += ", " + chip.Label
		}
		row := ui.Row().
			Style(style.Width(style.Fill), style.MinHeight(RowHeightTwoLine), style.Padding(10, ScreenMargin), style.Gap(rowGap), style.Align(style.Center)).
			Role(ui.RoleButton).Label(label).
			OnClick(func() {
				mygo.Haptics.Selection()
				open()
			})
		PressFill(row, theme.Palette{}).Children(func() {
			ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2)).Children(func() {
				Label(RowTitle, r.title, style.Color{}).Style(style.MaxLines(2))
				Label(Meta, r.text, style.Color{}).Style(style.SingleLine(true))
				theme.Tabular(Label(Meta, r.meta, style.Color{})).Style(style.SingleLine(true))
			})
			ui.Column().Style(style.Gap(4), style.Align(style.End), style.NoShrink(true)).Children(func() {
				for _, chip := range chips {
					Chip(chip)
				}
			})
		})
	})
}

// renderMemoryTopic shows one topic, to edit.
func renderMemoryTopic(st *state.AppState, s *Shell, ms *memoryUI, id string) {
	s.ensureMarkdownLinks(st)
	s.bindMarkdownTheme(st)
	preview := ui.NewSignal(false)
	ui.Watch(func() string { return id }, func(id, _ string) { ms.SelectedID.Set(id) })
	// "Keep both" goes on with a topic of its own.
	ui.Watch(ms.SelectedID.Get, func(now, _ string) {
		if now != "" && now != id {
			s.openPage(memoryPage, now)
		}
	})
	scroll := s.screenScroll(st)
	ui.DynamicOn(func() *memory.Draft {
		_ = st.Track(state.DomainData)
		if t := memory.Find(st, id); t != nil {
			return ms.Draft(*t)
		}
		return nil
	}, func(d *memory.Draft) {
		if d == nil {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainData, state.DomainConnection)
				EmptyState(theme.EmptyStateSpec{Icon: "brain", Title: "This topic isn't here", Body: "It was removed, or belongs to another hub."})
			})
			return
		}
		ui.Column().Key("mobile-memory-topic").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			// The buttons are up here, so that the keyboard leaves room for the text.
			ui.Row().Style(style.Width(style.Fill), style.Padding(8, ScreenMargin), style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				ui.Box().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
					ui.Dynamic(func() {
						at := 0
						if preview.Get() {
							at = 1
						}
						SegmentedFit("mobile-memory-mode", at, []Segment{{Label: "Edit"}, {Label: "Preview"}}, func(i int) { preview.Set(i == 1) })
					})
				})
				ui.Dynamic(func() {
					_ = st.Track(state.DomainData)
					busy, edited := ms.Busy(id)(), d.Edited()
					if edited {
						Button("mobile-memory-discard", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Discard", Disabled: busy}).OnClick(func() {
							st.Confirm("Discard your changes?", "What you wrote in this topic is lost.", "Discard", func() {
								gone := d.IsNew
								if ms.Discard(st, id); gone && s.Page == (PageRef{memoryPage, id}) {
									s.goBack(st)
								}
							})
						})
					}
					Button("mobile-memory-save", ButtonSpec{Variant: ButtonPrimary, Compact: true, Label: "Save", Loading: busy, Disabled: busy || !edited}).OnClick(func() {
						mygo.Haptics.Light()
						ms.Save(st, id, d, false)
					})
				})
			})
			ui.ScrollView().Key("mobile-memory-topic-scroll").TrackScroll(scroll).Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Padding(8, ScreenMargin, 36, ScreenMargin), style.Gap(16)).Children(func() {
					ui.DynamicOn(preview.Get, func(on bool) {
						if on {
							LabelBind(SheetTitle, func() string { return nonEmpty(d.Title.Get(), "Untitled topic") }, style.Color{}).Role(ui.RoleHeading).Level(2)
							s.markdownView(func(o *markdown.Options) {
								markdown.View(d.Body, o).Key("mobile-memory-preview").Style(style.Width(style.Fill))
							})
							return
						}
						Field("mobile-memory-title", d.Title, FieldSpec{Label: "Title"})
						Field("mobile-memory-desc", d.Desc, FieldSpec{Label: "Description"})
						ui.Column().Style(style.Width(style.Fill), style.Gap(LabelGap)).Children(func() {
							Label(Meta, "Text", style.Color{}).Style(style.Padding(0, 4))
							textBox("mobile-memory-body", d.Body, "Markdown works here", "Text", 8, 24)
						})
					})
					ui.Dynamic(func() { renderMemoryFacts(st, s, ms, d, id) })
				})
			})
		})
	})
}

func renderMemoryFacts(st *state.AppState, s *Shell, ms *memoryUI, d *memory.Draft, id string) {
	_ = st.Track(state.DomainData)
	t := memory.Find(st, id)
	if t == nil {
		return
	}
	c := ui.Current()
	ofProject := t.Scope != protocol.MemoryScopeUser
	if d.IsNew && ofProject { // Until it is saved it can go to another project, which touches the data.
		ui.Column().Style(style.Width(style.Fill), style.Gap(LabelGap)).Children(func() {
			Label(Meta, "Project", style.Color{}).Style(style.Padding(0, 4))
			ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Gap(8)).Children(func() {
				for _, pr := range st.Projects {
					name := nonEmpty(pr.Name, pr.RootPath)
					ChoiceChip("memory-project-"+pr.ID, ChoiceChipSpec{Label: name, Selected: pr.ID == d.Project.Peek(), AccessLabel: "Project " + name}).OnClick(func() {
						mygo.Haptics.Selection()
						d.SetProject(st, pr.ID)
					})
				}
			})
		})
	}
	Group(func() {
		fact := func(title, value string) {
			GroupRow("memory-"+title, GroupRowSpec{Title: title, Subtitle: value, Static: true})
		}
		where := memory.ScopeLabel(t.Scope)
		if ofProject {
			where += " · " + nonEmpty(projectNameByID(st, t.ProjectID), t.ProjectID)
		}
		fact("Scope", where)
		fact("File", t.File)
		fact("Updated", relativeTime(c.Now(), t.UpdatedAt))
		if from := t.SourceThreadID; from != "" {
			title := "Open the thread it came from"
			_ = st.Track(state.DomainThreads)
			if th, ok := chatThread(st, from); ok {
				title = threadDisplayTitle(*th)
			}
			GroupRow("memory-thread", GroupRowSpec{Title: "Source thread", Subtitle: title, Chevron: true}).OnClick(func() {
				mygo.Haptics.Selection()
				s.openThread(st, from)
			})
		}
	})
	if d.IsNew {
		return // There is nothing to forget on the hub yet.
	}
	label, icon := "Forget", "trash"
	tone := theme.ToneDanger
	if t.Forgotten {
		label, icon, tone = "Restore", "arrow.clockwise", theme.ToneNeutral
	}
	forgotten, name, busy := t.Forgotten, t.Title, ms.Busy(id)()
	Button("mobile-memory-forget", ButtonSpec{Variant: ButtonTonal, Tone: tone, Icon: icon, Label: label, Disabled: busy}).Style(style.Width(style.Fill)).OnClick(func() {
		mygo.Haptics.Light()
		ms.SetForgotten(st, id, !forgotten)
		if forgotten {
			st.PushToast(state.ToastSuccess, "Memory restored", name)
		} else {
			st.PushToast(state.ToastInfo, "Memory forgotten", "\"Show forgotten\" in the list has it, to restore.")
		}
	})
}
