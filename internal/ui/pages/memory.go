package pages

import (
	"fmt"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/memory"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type memoryPageState struct {
	*memory.State
	ListScroll   *ui.ScrollState
	DetailScroll *ui.ScrollState
	SearchEl     ui.Element
}

func newMemoryPageState() memoryPageState {
	return memoryPageState{State: memory.New(), ListScroll: ui.NewScrollState(), DetailScroll: ui.NewScrollState()}
}

// RenderMemory delegates legacy RouteMemory navigation to the unified Drive
// page with the Memory tab selected.
func (p *Pages) RenderMemory(st *state.AppState) ui.Element {
	return p.RenderDrive(st, state.Route{Kind: state.RouteDrive, Section: "memory"})
}

// renderDriveMemoryTab renders Nova's inspectable/editable local agent Memory
// tab inside Drive with scope filters, searchable topic list, inline Markdown
// editor + live preview, Save, Forget, Undo/Restore, and source thread links.
func (p *Pages) renderDriveMemoryTab(st *state.AppState) {
	pal := pagePalette(st)
	ms := &p.Memory

	filtered := ui.NewMemoFunc(func() []protocol.MemoryTopic {
		st.Track(state.DomainData)
		return ms.Filtered(st.MemoryTopics)
	}, nil)

	// Auto-select the first visible topic when none is selected.
	ui.Watch(func() string {
		list := filtered.Get()
		if ms.SelectedID.Get() == "" && len(list) > 0 {
			return list[0].ID
		}
		return ""
	}, func(pick, _ string) {
		if pick != "" {
			ms.SelectedID.Set(pick)
		}
	})

	// Edits follow the hub until something is typed, and a topic that the hub
	// doesn't have yet stays in the list when that is read again.
	ui.Watch(func() uint64 { return st.Track(state.DomainData) }, func(_, _ uint64) {
		ms.Keep(st)
	})

	pageToolbar("memory-toolbar", pal, func() {
		ui.Row().Style(style.Height(theme.PageBarHeight), style.Align(style.Stretch), style.Gap(theme.Space4), style.Margin(0, 0, 0, -theme.Space8)).Children(func() {
			for _, sc := range []struct{ key, label, scope string }{
				{"mem-scope-all", "All", ""},
				{"mem-scope-user", "User", string(protocol.MemoryScopeUser)},
				{"mem-scope-pu", "Project · User", string(protocol.MemoryScopeProjectUser)},
				{"mem-scope-proj", "Project", string(protocol.MemoryScopeProject)},
			} {
				scope := sc.scope
				pageTab(pageTabSpec{
					Key: sc.key, Group: "memory-scope", Label: sc.label,
					Count: func() string {
						st.Track(state.DomainData)
						return fmt.Sprintf("%d", memory.Count(st.MemoryTopics, scope, ms.ShowForgotten.Get()))
					},
					Active: func() bool { return ms.ScopeFilter.Get() == scope },
					OnClick: func() {
						ms.ScopeFilter.Set(scope)
					},
				}, pal)
			}
		})

		toolbarGroup(func() {
			pageSearch("mem-search", ms.Search, &ms.SearchEl, "Search memory topics...", 240)
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Padding(0, theme.Space4)).Children(func() {
				renderCheckToggle("mem-show-forgotten", ms.ShowForgotten.Get, func() {
					ms.ShowForgotten.Set(!ms.ShowForgotten.Peek())
				}, pal)
				theme.Small.Apply(ui.Text("Show forgotten")).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
			})
			primaryActionButton("mem-new-btn", "plus", "New Topic", func() {
				ms.NewTopic(st)
			})
		})
	})

	hairlineH()
	isSelected := ui.NewSelector(ms.SelectedID)
	ui.Row().Key("memory-body").Style(style.Grow(1), style.Width(style.Fill), style.Overflow(style.Clip)).Children(func() {
		// Left list of memory topics
		ui.Column().Key("memory-list-col").
			Style(style.Width(320), style.Height(style.Fill), style.Background(func() style.Color { return pal.Get().Panel }), style.Padding(theme.Space8), style.NoShrink(true)).
			Children(func() {
				ui.Show(func() bool { return len(filtered.Get()) == 0 }, func() {
					theme.EmptyStateWith(theme.EmptyStateSpec{
						Icon:  "brain",
						Title: "No memory topics",
						Body:  "Memory holds what agents should keep in mind across threads. Add a topic, or let Nova save preferences from a thread.",
					})
				}, func() {
					ui.ScrollView().Key("mem-list-scroll").TrackScroll(ms.ListScroll).Style(style.Grow(1), style.Width(style.Fill)).Children(func() {
						ui.For(filtered, func(t protocol.MemoryTopic) string { return t.ID }, func(topic protocol.MemoryTopic) {
							tid := topic.ID
							row := ui.ButtonBase().Key("mem-row-"+tid).
								Label(topic.Title).
								Style(
									style.Width(style.Fill),
									style.Height(56),
									style.Padding(0, theme.Space12),
									style.Gap(theme.Space8),
									style.Align(style.Center),
									style.Justify(style.Start),
									style.Radius(theme.RowRadius),
									style.Cursor(style.CursorPointer),
									style.NoShrink(true),
									theme.HoverFade,
									style.Dynamic(func() style.Attr {
										cp := pal.Get()
										if isSelected.Is(tid) {
											return style.Background(cp.Active)
										}
										return style.Of(
											style.Background(style.Transparent),
											style.Hover(style.Background(cp.Hover)),
											style.Pressed(style.Background(cp.Active)),
										)
									}),
								).
								Draw(func(pt *ui.Painter, r ui.Rect) {
									if ui.Untrack(func() bool { return isSelected.Is(tid) }) {
										barH := max(r.H-16, min(r.H, 12))
										pt.Fill(ui.Rect{X: r.X, Y: r.Y + (r.H-barH)/2, W: 2, H: barH}, style.Palette.Accent, 1)
									}
								})
							row.OnClick(func() {
								ms.SelectedID.Set(tid)
							})
							row.Children(func() {
								ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
									ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
										rowTitle(nonEmpty(topic.Title, topic.File)).Style(style.Grow(1))
										if topic.Forgotten {
											theme.TonalChip(theme.ToneWarning, "Forgotten")
										}
										theme.Tabular(theme.Small.Apply(ui.Text(formatRelTime(topic.UpdatedAt)))).Style(style.TextColor(func() style.Color { return pal.Get().TextFaint }), style.SingleLine(true))
									})
									ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
										theme.Small.Apply(ui.Text(nonEmpty(topic.Description, topic.File))).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true), style.Grow(1))
										theme.Small.Apply(ui.Text(memory.ScopeLabel(topic.Scope))).Style(style.TextColor(func() style.Color { return pal.Get().TextFaint }), style.SingleLine(true))
									})
								})
							})
						})
					})
				})
			})

		hairlineV()

		// Right side detail panel with inline Markdown editor + live preview
		ui.DynamicOn(func() string {
			st.Track(state.DomainData)
			sel := ms.SelectedID.Get()
			for i := range st.MemoryTopics {
				if st.MemoryTopics[i].ID == sel {
					return sel
				}
			}
			return ""
		}, func(selID string) {
			if selID == "" {
				theme.EmptyStateWith(theme.EmptyStateSpec{Icon: "brain", Title: "Select a memory topic", Body: "Inspect, edit, forget, or restore local agent memory files."})
				return
			}
			p.renderMemoryDetail(st, ms, selID, pal)
		})
	})
}

func (p *Pages) renderMemoryDetail(st *state.AppState, ms *memoryPageState, tid string, pal *ui.Memo[theme.Palette]) {
	findTopic := func() *protocol.MemoryTopic { return memory.Find(st, tid) }
	topic := findTopic()
	if topic == nil {
		return
	}
	draft := ms.Draft(*topic)

	ui.Column().Key("mem-detail-"+tid).Style(style.Grow(1), style.Height(style.Fill), style.Background(func() style.Color { return pal.Get().Panel }), style.Overflow(style.Clip)).Children(func() {
		// Action header
		ui.Row().Style(style.Width(style.Fill), style.Height(theme.PageBarHeight), style.Padding(0, theme.Space16, 0, theme.Space24), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Background(func() style.Color { return pal.Get().Panel }), style.NoShrink(true)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
				theme.Tabular(theme.Mono.Apply(ui.Text(topic.File))).Style(style.TextColor(style.Palette.TextMuted), style.SingleLine(true))
				ui.Show(func() bool {
					st.Track(state.DomainData)
					t := findTopic()
					return t != nil && t.Forgotten
				}, func() {
					theme.TonalChip(theme.ToneWarning, "Forgotten")
				})
			})

			toolbarGroup(func() {
				if topic.SourceThreadID != "" {
					srcID := topic.SourceThreadID
					ghostActionButton("mem-src-thread", "bubble.left.and.bubble.right", "Source Thread", func() {
						st.OpenOrFocusThread(srcID)
					})
				}
				ui.Show(func() bool {
					st.Track(state.DomainData)
					t := findTopic()
					return t != nil && t.Forgotten
				}, func() {
					subtleActionButton("mem-restore-btn", "arrow.clockwise", "Undo / Restore", false, func() {
						ms.SetForgotten(st, tid, false)
						st.PushToast(state.ToastSuccess, "Memory restored", topic.Title)
					})
				}, func() {
					subtleActionButton("mem-forget-btn", "trash", "Forget", true, func() {
						ms.SetForgotten(st, tid, true)
						st.PushToast(state.ToastInfo, "Memory forgotten", "Enable 'Show forgotten' to undo/restore.")
					})
				})
				primaryActionButton("mem-save-btn", "checkmark", "Save", func() {
					ms.Save(st, tid, draft, false)
				})
			})
		})

		ui.ScrollView().Key("mem-det-scroll").TrackScroll(ms.DetailScroll).Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space4, theme.Space24, theme.Space24, theme.Space24), style.Gap(theme.Space16)).Children(func() {
			theme.Heading.Apply(ui.Text(func() string {
				return nonEmpty(draft.Title.Get(), "Untitled topic")
			})).Style(style.TextColor(style.Palette.Text), style.SingleLine(true))
			ui.Column().Style(style.Width(style.Fill)).Children(func() {
				propRow("Scope", func() {
					theme.Body.Apply(ui.Text(func() string {
						st.Track(state.DomainData)
						label := memory.ScopeLabel(topic.Scope)
						if topic.Scope != protocol.MemoryScopeUser {
							label += " · " + projectName(st, draft.Project.Get())
						}
						return label
					})).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
					// Until it is saved it can go to another project.
					if draft.IsNew && topic.Scope != protocol.MemoryScopeUser {
						renderProjectChoice(st, "mem-new-project", draft.Project, func(protocol.Project) string { return "" }, "", func(id string) {
							draft.SetProject(st, id)
						}, pal)
					}
				})
				propRow("Updated", func() {
					theme.Tabular(theme.Body.Apply(ui.Text(func() string {
						st.Track(state.DomainData)
						if t := findTopic(); t != nil {
							return formatRelTime(t.UpdatedAt)
						}
						return "—"
					}))).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
				})
			})
			ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space12)).Children(func() {
				ui.Column().Style(style.Grow(1), style.Basis(0)).Children(func() {
					formLabel("Title")
					theme.Field(draft.Title, theme.FieldSpec{}).
						Key("mem-ed-title").
						Style(style.Width(style.Fill), style.Margin(theme.Space6, 0, 0, 0))
				})
				ui.Column().Style(style.Grow(1), style.Basis(0)).Children(func() {
					formLabel("Description")
					theme.Field(draft.Desc, theme.FieldSpec{}).
						Key("mem-ed-desc").
						Style(style.Width(style.Fill), style.Margin(theme.Space6, 0, 0, 0))
				})
			})

			// Side-by-side Markdown Editor + Live Preview
			ui.Row().Key("mem-split-edit").Style(style.Width(style.Fill), style.Gap(theme.Space12), style.Align(style.Stretch)).Children(func() {
				ui.Column().Style(style.Grow(1), style.Basis(0), style.Gap(theme.Space6)).Children(func() {
					formLabel("Markdown Source")
					ui.TextArea(draft.Body).
						Placeholder("Write memory notes in Markdown...").
						Key("mem-ed-body").
						Style(style.Width(style.Fill), style.Height(320))
				})

				ui.Column().Style(style.Grow(1), style.Basis(0), style.Gap(theme.Space6)).Children(func() {
					formLabel("Live Preview")
					theme.CardSurface(ui.Column().Key("mem-preview-box"), theme.Palette{}).
						Style(style.Width(style.Fill), style.MinHeight(320), style.Padding(theme.Space12, theme.Space16)).
						Children(func() {
							markdown.View(draft.Body, &p.MarkdownOpts).
								Key("mem-live-md-" + tid).
								Style(style.Width(style.Fill))
						})
				})
			})
		})
	})
}
