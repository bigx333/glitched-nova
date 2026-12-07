package pages

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// TODO(mygo 1.0): a ui.ScrollState is made with ui.NewScrollState() and bound with .TrackScroll(state); read its X(), Y(), MaxX() and MaxY(), and scroll with state.ScrollTo(x, y) (math.MaxFloat32 is the end)
// TODO(mygo 1.0): ui.Handle is gone: an ui.Element lasts as long as the element; keep it with .Ref(&el)
type memoryPageState struct {
	ScopeFilter   string // "" | "user" | "project_user" | "project"
	ShowForgotten bool
	Search        string

	SelectedID    string
	DraftTitle    string
	DraftDesc     string
	DraftBody     string
	DraftLoadedID string

	ListScroll   ui.ScrollState
	DetailScroll ui.ScrollState
	SearchHandle ui.Handle
}

func newMemoryPageState() memoryPageState {
	return memoryPageState{}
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
	pal := theme.Current()
	ms := &p.Memory

	pageToolbar("memory-toolbar", func() {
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
					Count:  fmt.Sprintf("%d", countMemory(st.MemoryTopics, scope, ms.ShowForgotten)),
					Active: ms.ScopeFilter == scope, OnClick: func() { ms.ScopeFilter = scope },
				})
			}
		})

		toolbarGroup(func() {
			pageSearch("mem-search", &ms.Search, &ms.SearchHandle, "Search memory topics...", 240)
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space6), style.Padding(0, theme.Space4)).Children(func() {
				renderCheckToggle("mem-show-forgotten", ms.ShowForgotten, func() {
					ms.ShowForgotten = !ms.ShowForgotten
				})
				theme.Small.Apply(ui.Text("Show forgotten")).TextColor(pal.TextSecondary)
			})
			primaryActionButton("mem-new-btn", "plus", "New Topic", func() {
				now := time.Now()
				scope := protocol.MemoryScopeUser
				if ms.ScopeFilter != "" {
					scope = protocol.MemoryScope(ms.ScopeFilter)
				}
				topic := protocol.MemoryTopic{
					ID:          nextLocalID("mem"),
					Scope:       scope,
					File:        fmt.Sprintf("topic-%d.md", len(st.MemoryTopics)+1),
					Title:       "Untitled Memory Topic",
					Description: "Local agent preference or note",
					Body:        "## Key Context\n\n- Add persistent guidance here.\n",
					CreatedAt:   now,
					UpdatedAt:   now,
				}
				st.MemoryTopics = append([]protocol.MemoryTopic{topic}, st.MemoryTopics...)
				ms.SelectedID = topic.ID
				ms.DraftLoadedID = ""
			})
		})
	})

	filtered := filterMemoryTopics(st.MemoryTopics, ms)
	if ms.SelectedID == "" && len(filtered) > 0 {
		ms.SelectedID = filtered[0].ID
	}

	hairlineH()
	ui.Row().Key("memory-body").Style(style.Grow(1), style.Width(style.Fill), style.Overflow(style.Clip)).Children(func() {
		// Left list of memory topics
		// TODO(mygo 1.0): .Background(pal.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Column().Key("memory-list-col").
			Style(style.Width(320), style.Height(style.Fill), style.Background(pal.Panel), style.Padding(theme.Space8), style.NoShrink(true)).
			Children(func() {
				if len(filtered) == 0 {
					theme.EmptyStateWith(theme.EmptyStateSpec{
						Icon:  "brain",
						Title: "No memory topics",
						Body:  "Memory holds what agents should keep in mind across threads. Add a topic, or let Nova save preferences from a thread.",
					})
					return
				}
				ui.ScrollView().Key("mem-list-scroll").TrackScroll(&ms.ListScroll).Style(style.Grow(1), style.Width(style.Fill)).Children(func() {
					// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					for _, t := range filtered {
						topic := t
						isSel := ms.SelectedID == topic.ID
						row := theme.ListRow("mem-row-"+topic.ID, theme.ListRowSpec{Height: 56, Selected: isSel, AccentBar: isSel}).
							Padding(0, theme.Space12).
							Label(topic.Title)
						row.OnClick(func() {
							ms.SelectedID = topic.ID
							ms.DraftLoadedID = ""
						})
						row.Children(func() {
							ui.Column().Style(style.Grow(1), style.Gap(theme.Space2)).Children(func() {
								ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
									rowTitle(nonEmpty(topic.Title, topic.File)).Style(style.Grow(1))
									if topic.Forgotten {
										theme.TonalChip(theme.ToneWarning, "Forgotten")
									}
									theme.Tabular(theme.Small.Apply(ui.Text(formatRelTime(topic.UpdatedAt)))).TextColor(pal.TextFaint).SingleLine()
								})
								ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
									theme.Small.Apply(ui.Text(nonEmpty(topic.Description, topic.File))).TextColor(pal.TextMuted).SingleLine().Grow(1)
									theme.Small.Apply(ui.Text(memoryScopeLabel(topic.Scope))).TextColor(pal.TextFaint).SingleLine()
								})
							})
						})
					}
				})
			})

		hairlineV()

		// Right side detail panel with inline Markdown editor + live preview
		var active *protocol.MemoryTopic
		for i := range st.MemoryTopics {
			if st.MemoryTopics[i].ID == ms.SelectedID {
				active = &st.MemoryTopics[i]
				break
			}
		}
		if active == nil {
			theme.EmptyStateWith(theme.EmptyStateSpec{Icon: "brain", Title: "Select a memory topic", Body: "Inspect, edit, forget, or restore local agent memory files."})
			return
		}
		p.renderMemoryDetail(st, ms, active)
	})
}

func (p *Pages) renderMemoryDetail(st *state.AppState, ms *memoryPageState, topic *protocol.MemoryTopic) {
	c := ui.Current()
	pal := theme.Current()
	if ms.DraftLoadedID != topic.ID {
		ms.DraftLoadedID = topic.ID
		ms.DraftTitle = topic.Title
		ms.DraftDesc = topic.Description
		ms.DraftBody = topic.Body
	}
	tid := topic.ID

	// TODO(mygo 1.0): .Background(pal.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Key("mem-detail-"+tid).Style(style.Grow(1), style.Height(style.Fill), style.Background(pal.Panel), style.Overflow(style.Clip)).Children(func() {
		// Action header
		// TODO(mygo 1.0): .Background(pal.Panel) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Style(style.Width(style.Fill), style.Height(theme.PageBarHeight), style.Padding(0, theme.Space16, 0, theme.Space24), style.Align(style.Center), style.Justify(style.SpaceBetween), style.Background(pal.Panel), style.NoShrink(true)).Children(func() {
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
				theme.Tabular(theme.Mono.Apply(ui.Text(topic.File))).TextColor(pal.TextMuted).SingleLine()
				if topic.Forgotten {
					theme.TonalChip(theme.ToneWarning, "Forgotten")
				}
			})

			toolbarGroup(func() {
				if topic.SourceThreadID != "" {
					srcID := topic.SourceThreadID
					ghostActionButton("mem-src-thread", "bubble.left.and.bubble.right", "Source Thread", func() {
						st.OpenOrFocusThread(srcID)
					})
				}
				if topic.Forgotten {
					subtleActionButton("mem-restore-btn", "arrow.clockwise", "Undo / Restore", false, func() {
						topic.Forgotten = false
						topic.ForgottenAt = nil
						topic.UpdatedAt = time.Now()
						runRPC(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodMemoryRestore, protocol.IDParams{ID: tid}, nil)
						}, nil)
						st.PushToast(state.ToastSuccess, "Memory restored", topic.Title)
					})
				} else {
					subtleActionButton("mem-forget-btn", "trash", "Forget", true, func() {
						now := time.Now()
						topic.Forgotten = true
						topic.ForgottenAt = &now
						topic.UpdatedAt = now
						runRPC(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodMemoryForget, protocol.IDParams{ID: tid}, nil)
						}, nil)
						st.PushToast(state.ToastInfo, "Memory forgotten", "Enable 'Show forgotten' to undo/restore.")
					})
				}
				primaryActionButton("mem-save-btn", "checkmark", "Save", func() {
					topic.Title = strings.TrimSpace(ms.DraftTitle)
					topic.Description = strings.TrimSpace(ms.DraftDesc)
					topic.Body = ms.DraftBody
					topic.UpdatedAt = time.Now()
					params := protocol.MemorySaveParams{
						ID:             topic.ID,
						Scope:          topic.Scope,
						ProjectID:      topic.ProjectID,
						File:           topic.File,
						Title:          topic.Title,
						Description:    topic.Description,
						Body:           topic.Body,
						SourceThreadID: topic.SourceThreadID,
					}
					runRPC(st, func(ctx context.Context) error {
						return st.Backend.Call(ctx, protocol.MethodMemorySave, params, nil)
					}, nil)
					st.PushToast(state.ToastSuccess, "Memory saved", topic.Title)
				})
			})
		})

		ui.ScrollView().Key("mem-det-scroll").TrackScroll(&ms.DetailScroll).Style(style.Grow(1), style.Width(style.Fill), style.Padding(theme.Space4, theme.Space24, theme.Space24, theme.Space24), style.Gap(theme.Space16)).Children(func() {
			theme.Heading.Apply(ui.Text(nonEmpty(ms.DraftTitle, "Untitled topic"))).TextColor(pal.Text).SingleLine()
			ui.Column().Style(style.Width(style.Fill)).Children(func() {
				propRow("Scope", func() {
					theme.Body.Apply(ui.Text(memoryScopeLabel(topic.Scope))).TextColor(pal.TextSecondary)
				})
				propRow("Updated", func() {
					theme.Tabular(theme.Body.Apply(ui.Text(formatRelTime(topic.UpdatedAt)))).TextColor(pal.TextSecondary)
				})
			})
			ui.Row().Style(style.Width(style.Fill), style.Gap(theme.Space12)).Children(func() {
				ui.Column().Style(style.Grow(1), style.Basis(0)).Children(func() {
					formLabel("Title")
					// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
					theme.Field(c.Key("mem-ed-title"), &ms.DraftTitle, theme.FieldSpec{}).FillWidth().Margin(theme.Space6, 0, 0, 0)
				})
				ui.Column().Style(style.Grow(1), style.Basis(0)).Children(func() {
					formLabel("Description")
					theme.Field(c.Key("mem-ed-desc"), &ms.DraftDesc, theme.FieldSpec{}).FillWidth().Margin(theme.Space6, 0, 0, 0)
				})
			})

			// Side-by-side Markdown Editor + Live Preview
			ui.Row().Key("mem-split-edit").Style(style.Width(style.Fill), style.Gap(theme.Space12), style.Align(style.Stretch)).Children(func() {
				ui.Column().Style(style.Grow(1), style.Basis(0), style.Gap(theme.Space6)).Children(func() {
					formLabel("Markdown Source")
					// TODO(mygo 1.0): ui.TextArea takes a signal in 1.0, not a pointer: keep ms.DraftBody in a *ui.Signal and pass it
					ui.TextArea(&ms.DraftBody).
						Placeholder("Write memory notes in Markdown...").Key("mem-ed-body").
						Style(style.Width(style.Fill), style.Height(320))

				})

				ui.Column().Style(style.Grow(1), style.Basis(0), style.Gap(theme.Space6)).Children(func() {
					formLabel("Live Preview")
					theme.CardSurface(ui.Column().Key("mem-preview-box"), pal).
						FillWidth().
						MinHeight(320).
						Padding(theme.Space12, theme.Space16).Children(func() {
						markdown.View(c.Key("mem-live-md-"+tid), ms.DraftBody, &p.MarkdownOpts).FillWidth()
					})
				})
			})
		})
	})
}

func countMemory(topics []protocol.MemoryTopic, scope string, includeForgotten bool) int {
	n := 0
	for _, t := range topics {
		if t.Forgotten && !includeForgotten {
			continue
		}
		if scope != "" && string(t.Scope) != scope {
			continue
		}
		n++
	}
	return n
}

func filterMemoryTopics(topics []protocol.MemoryTopic, ms *memoryPageState) []protocol.MemoryTopic {
	out := make([]protocol.MemoryTopic, 0, len(topics))
	for _, t := range topics {
		if t.Forgotten && !ms.ShowForgotten {
			continue
		}
		if ms.ScopeFilter != "" && string(t.Scope) != ms.ScopeFilter {
			continue
		}
		if !matchesQuery(ms.Search, t.Title, t.Description, t.File, t.Body) {
			continue
		}
		out = append(out, t)
	}
	return out
}

func memoryScopeLabel(s protocol.MemoryScope) string {
	switch s {
	case protocol.MemoryScopeProjectUser:
		return "Project · User"
	case protocol.MemoryScopeProject:
		return "Project"
	default:
		return "User"
	}
}
