package pages

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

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
func (p *Pages) RenderMemory(c *ui.Context, st *state.AppState) ui.Element {
	return p.RenderDrive(c, st, state.Route{Kind: state.RouteDrive, Section: "memory"})
}

// renderDriveMemoryTab renders Nova's inspectable/editable local agent Memory
// tab inside Drive with scope filters, searchable topic list, inline Markdown
// editor + live preview, Save, Forget, Undo/Restore, and source thread links.
func (p *Pages) renderDriveMemoryTab(c *ui.Context, st *state.AppState) {
	pal := theme.Current(c)
	ms := &p.Memory

	pageToolbar(c, "memory-toolbar", func() {
		ui.Row(c).Height(theme.PageBarHeight).AlignItems(ui.Stretch).Gap(theme.Space4).Margin(0, 0, 0, -theme.Space8).Children(func() {
			for _, sc := range []struct{ key, label, scope string }{
				{"mem-scope-all", "All", ""},
				{"mem-scope-user", "User", string(protocol.MemoryScopeUser)},
				{"mem-scope-pu", "Project · User", string(protocol.MemoryScopeProjectUser)},
				{"mem-scope-proj", "Project", string(protocol.MemoryScopeProject)},
			} {
				scope := sc.scope
				pageTab(c, pageTabSpec{
					Key: sc.key, Group: "memory-scope", Label: sc.label,
					Count:  fmt.Sprintf("%d", countMemory(st.MemoryTopics, scope, ms.ShowForgotten)),
					Active: ms.ScopeFilter == scope, OnClick: func() { ms.ScopeFilter = scope },
				})
			}
		})

		toolbarGroup(c, func() {
			pageSearch(c, "mem-search", &ms.Search, &ms.SearchHandle, "Search memory topics...", 240)
			ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Padding(0, theme.Space4).Children(func() {
				renderCheckToggle(c, "mem-show-forgotten", ms.ShowForgotten, func() {
					ms.ShowForgotten = !ms.ShowForgotten
				})
				theme.Small.Apply(ui.Text(c, "Show forgotten")).TextColor(pal.TextSecondary)
			})
			primaryActionButton(c, "mem-new-btn", "plus", "New Topic", func() {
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

	hairlineH(c)
	ui.Row(c.Key("memory-body")).Grow(1).FillWidth().Clip().Children(func() {
		// Left list of memory topics
		ui.Column(c.Key("memory-list-col")).
			Width(320).
			FillHeight().
			Background(pal.Panel).
			Padding(theme.Space8).
			Shrink(0).
			Children(func() {
				if len(filtered) == 0 {
					theme.EmptyStateWith(c, theme.EmptyStateSpec{
						Icon:  "brain",
						Title: "No memory topics",
						Body:  "Memory holds what agents should keep in mind across threads. Add a topic, or let Nova save preferences from a thread.",
					})
					return
				}
				ui.Scroll(c.Key("mem-list-scroll")).TrackScroll(&ms.ListScroll).Grow(1).FillWidth().Children(func() {
					for _, t := range filtered {
						topic := t
						isSel := ms.SelectedID == topic.ID
						row := theme.ListRow(c, "mem-row-"+topic.ID, theme.ListRowSpec{Height: 56, Selected: isSel, AccentBar: isSel}).
							Padding(0, theme.Space12).
							Label(topic.Title)
						row.OnClick(func() {
							ms.SelectedID = topic.ID
							ms.DraftLoadedID = ""
						})
						row.Children(func() {
							ui.Column(c).Grow(1).Gap(theme.Space2).Children(func() {
								ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(theme.Space6).Children(func() {
									rowTitle(c, nonEmpty(topic.Title, topic.File)).Grow(1)
									if topic.Forgotten {
										theme.TonalChip(c, theme.ToneWarning, "Forgotten")
									}
									theme.Tabular(theme.Small.Apply(ui.Text(c, formatRelTime(topic.UpdatedAt)))).TextColor(pal.TextFaint).SingleLine()
								})
								ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(theme.Space6).Children(func() {
									theme.Small.Apply(ui.Text(c, nonEmpty(topic.Description, topic.File))).TextColor(pal.TextMuted).SingleLine().Grow(1)
									theme.Small.Apply(ui.Text(c, memoryScopeLabel(topic.Scope))).TextColor(pal.TextFaint).SingleLine()
								})
							})
						})
					}
				})
			})

		hairlineV(c)

		// Right side detail panel with inline Markdown editor + live preview
		var active *protocol.MemoryTopic
		for i := range st.MemoryTopics {
			if st.MemoryTopics[i].ID == ms.SelectedID {
				active = &st.MemoryTopics[i]
				break
			}
		}
		if active == nil {
			theme.EmptyStateWith(c, theme.EmptyStateSpec{Icon: "brain", Title: "Select a memory topic", Body: "Inspect, edit, forget, or restore local agent memory files."})
			return
		}
		p.renderMemoryDetail(c, st, ms, active)
	})
}

func (p *Pages) renderMemoryDetail(c *ui.Context, st *state.AppState, ms *memoryPageState, topic *protocol.MemoryTopic) {
	pal := theme.Current(c)
	if ms.DraftLoadedID != topic.ID {
		ms.DraftLoadedID = topic.ID
		ms.DraftTitle = topic.Title
		ms.DraftDesc = topic.Description
		ms.DraftBody = topic.Body
	}
	tid := topic.ID

	ui.Column(c.Key("mem-detail-" + tid)).Grow(1).FillHeight().Background(pal.Panel).Clip().Children(func() {
		// Action header
		ui.Row(c).FillWidth().Height(theme.PageBarHeight).Padding(0, theme.Space16, 0, theme.Space24).AlignItems(ui.Center).Justify(ui.SpaceBetween).Background(pal.Panel).Shrink(0).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Children(func() {
				theme.Tabular(theme.Mono.Apply(ui.Text(c, topic.File))).TextColor(pal.TextMuted).SingleLine()
				if topic.Forgotten {
					theme.TonalChip(c, theme.ToneWarning, "Forgotten")
				}
			})

			toolbarGroup(c, func() {
				if topic.SourceThreadID != "" {
					srcID := topic.SourceThreadID
					ghostActionButton(c, "mem-src-thread", "bubble.left.and.bubble.right", "Source Thread", func() {
						st.OpenOrFocusThread(srcID)
					})
				}
				if topic.Forgotten {
					subtleActionButton(c, "mem-restore-btn", "arrow.clockwise", "Undo / Restore", false, func() {
						topic.Forgotten = false
						topic.ForgottenAt = nil
						topic.UpdatedAt = time.Now()
						runRPC(st, func(ctx context.Context) error {
							return st.Backend.Call(ctx, protocol.MethodMemoryRestore, protocol.IDParams{ID: tid}, nil)
						}, nil)
						st.PushToast(state.ToastSuccess, "Memory restored", topic.Title)
					})
				} else {
					subtleActionButton(c, "mem-forget-btn", "trash", "Forget", true, func() {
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
				primaryActionButton(c, "mem-save-btn", "checkmark", "Save", func() {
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

		ui.Scroll(c.Key("mem-det-scroll")).TrackScroll(&ms.DetailScroll).Grow(1).FillWidth().Padding(theme.Space4, theme.Space24, theme.Space24, theme.Space24).Gap(theme.Space16).Children(func() {
			theme.Heading.Apply(ui.Text(c, nonEmpty(ms.DraftTitle, "Untitled topic"))).TextColor(pal.Text).SingleLine()
			ui.Column(c).FillWidth().Children(func() {
				propRow(c, "Scope", func() {
					theme.Body.Apply(ui.Text(c, memoryScopeLabel(topic.Scope))).TextColor(pal.TextSecondary)
				})
				propRow(c, "Updated", func() {
					theme.Tabular(theme.Body.Apply(ui.Text(c, formatRelTime(topic.UpdatedAt)))).TextColor(pal.TextSecondary)
				})
			})
			ui.Row(c).FillWidth().Gap(theme.Space12).Children(func() {
				ui.Column(c).Grow(1).Basis(0).Children(func() {
					formLabel(c, "Title")
					theme.Field(c.Key("mem-ed-title"), &ms.DraftTitle, theme.FieldSpec{}).FillWidth().Margin(theme.Space6, 0, 0, 0)
				})
				ui.Column(c).Grow(1).Basis(0).Children(func() {
					formLabel(c, "Description")
					theme.Field(c.Key("mem-ed-desc"), &ms.DraftDesc, theme.FieldSpec{}).FillWidth().Margin(theme.Space6, 0, 0, 0)
				})
			})

			// Side-by-side Markdown Editor + Live Preview
			ui.Row(c.Key("mem-split-edit")).FillWidth().Gap(theme.Space12).AlignItems(ui.Stretch).Children(func() {
				ui.Column(c).Grow(1).Basis(0).Gap(theme.Space6).Children(func() {
					formLabel(c, "Markdown Source")
					ui.TextArea(c.Key("mem-ed-body"), &ms.DraftBody).
						FillWidth().
						Height(320).
						Placeholder("Write memory notes in Markdown...")
				})

				ui.Column(c).Grow(1).Basis(0).Gap(theme.Space6).Children(func() {
					formLabel(c, "Live Preview")
					theme.CardSurface(ui.Column(c.Key("mem-preview-box")), pal).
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
