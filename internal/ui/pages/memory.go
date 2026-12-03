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

	ListScroll    ui.ScrollState
	DetailScroll  ui.ScrollState
	SearchHandle  ui.Handle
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
		ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
			filterChip(c, "mem-scope-all", "All", countMemory(st.MemoryTopics, "", ms.ShowForgotten), ms.ScopeFilter == "", func() {
				ms.ScopeFilter = ""
			})
			filterChip(c, "mem-scope-user", "User", countMemory(st.MemoryTopics, string(protocol.MemoryScopeUser), ms.ShowForgotten), ms.ScopeFilter == string(protocol.MemoryScopeUser), func() {
				ms.ScopeFilter = string(protocol.MemoryScopeUser)
			})
			filterChip(c, "mem-scope-pu", "Project · User", countMemory(st.MemoryTopics, string(protocol.MemoryScopeProjectUser), ms.ShowForgotten), ms.ScopeFilter == string(protocol.MemoryScopeProjectUser), func() {
				ms.ScopeFilter = string(protocol.MemoryScopeProjectUser)
			})
			filterChip(c, "mem-scope-proj", "Project", countMemory(st.MemoryTopics, string(protocol.MemoryScopeProject), ms.ShowForgotten), ms.ScopeFilter == string(protocol.MemoryScopeProject), func() {
				ms.ScopeFilter = string(protocol.MemoryScopeProject)
			})
		})

		ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
			ui.TextInput(c.Key("mem-search"), &ms.Search).
				Bind(&ms.SearchHandle).
				Placeholder("Search memory topics...").
				Width(210).
				Height(30).
				Padding(0, 10)
			renderCheckToggle(c, "mem-show-forgotten", ms.ShowForgotten, func() {
				ms.ShowForgotten = !ms.ShowForgotten
			})
			ui.Text(c, "Show forgotten").FontSize(12).TextColor(pal.TextMuted)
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

	tk := novaStyle(pal)
	ui.Row(c.Key("memory-body")).Grow(1).FillWidth().Clip().Children(func() {
		// Left list of memory topics on Nova section wash
		ui.Column(c.Key("memory-list-col")).
			Width(330).
			FillHeight().
			Background(tk.Section).
			Padding(10).
			Gap(6).
			Shrink(0).
			Children(func() {
				if len(filtered) == 0 {
					theme.EmptyState(c, "brain", "No memory topics", "Create a topic or let Nova remember preferences from threads.", nil)
					return
				}
				ui.Scroll(c.Key("mem-list-scroll")).TrackScroll(&ms.ListScroll).Grow(1).FillWidth().Gap(6).Children(func() {
					for _, t := range filtered {
						topic := t
						isSel := ms.SelectedID == topic.ID
						row := applyCardChrome(
							ui.ButtonBase(c.Key("mem-row-"+topic.ID)).
								FillWidth().
								Padding(10, 12).
								Label(topic.Title),
							tk,
						)
						if isSel {
							row.Border(1, pal.Accent.Alpha(0.55))
						} else if row.Hovered() {
							row.Background(tk.CardHover)
						}
						row.OnClick(func() {
							ms.SelectedID = topic.ID
							ms.DraftLoadedID = ""
						})
						row.Children(func() {
							ui.Column(c).FillWidth().Gap(4).Children(func() {
								ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(6).Children(func() {
									ui.Text(c, nonEmpty(topic.Title, topic.File)).FontSize(12.5).FontWeight(500).TextColor(pal.Text).SingleLine().Grow(1)
									if topic.Forgotten {
										theme.Badge(c, "Forgotten", tk.WarningFg, pal.WarningSoft)
									} else {
										theme.Badge(c, memoryScopeLabel(topic.Scope), tk.Info, pal.InfoSoft)
									}
								})
								if topic.Description != "" {
									ui.Text(c, topic.Description).FontSize(11.5).TextColor(tk.Muted1).SingleLine()
								}
								ui.Text(c, topic.File+" · "+formatRelTime(topic.UpdatedAt)).FontSize(10.5).Font("monospace").TextColor(tk.Muted2)
							})
						})
					}
				})
			})

		hairlineV(c, tk)

		// Right side detail panel with inline Markdown editor + live preview
		var active *protocol.MemoryTopic
		for i := range st.MemoryTopics {
			if st.MemoryTopics[i].ID == ms.SelectedID {
				active = &st.MemoryTopics[i]
				break
			}
		}
		if active == nil {
			theme.EmptyState(c, "brain", "Select a memory topic", "Inspect, edit, forget, or restore local agent memory files.", nil)
			return
		}
		p.renderMemoryDetail(c, st, ms, active)
	})
}

func (p *Pages) renderMemoryDetail(c *ui.Context, st *state.AppState, ms *memoryPageState, topic *protocol.MemoryTopic) {
	pal := theme.Current(c)
	tk := novaStyle(pal)
	if ms.DraftLoadedID != topic.ID {
		ms.DraftLoadedID = topic.ID
		ms.DraftTitle = topic.Title
		ms.DraftDesc = topic.Description
		ms.DraftBody = topic.Body
	}
	tid := topic.ID

	ui.Column(c.Key("mem-detail-"+tid)).Grow(1).FillHeight().Background(pal.Panel).Clip().Children(func() {
		// Action header
		ui.Row(c).FillWidth().Height(44).Padding(0, 16).AlignItems(ui.Center).Justify(ui.SpaceBetween).Background(pal.Panel).Shrink(0).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Children(func() {
				theme.Badge(c, memoryScopeLabel(topic.Scope), tk.PrimaryInk, pal.AccentSoft)
				ui.Text(c, topic.File).FontSize(12).Font("monospace").TextColor(tk.Muted1)
				if topic.SourceThreadID != "" {
					srcID := topic.SourceThreadID
					subtleActionButton(c, "mem-src-thread", "bubble.left.and.bubble.right", "Source Thread", false, func() {
						st.OpenOrFocusThread(srcID)
					})
				}
			})

			ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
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
		hairlineH(c, tk)

		ui.Scroll(c.Key("mem-det-scroll")).TrackScroll(&ms.DetailScroll).Grow(1).FillWidth().Padding(16).Gap(12).Children(func() {
			ui.Row(c).FillWidth().Gap(10).Children(func() {
				ui.Column(c).Grow(1).Gap(4).Children(func() {
					ui.Text(c, "Title").FontSize(11.5).FontWeight(500).TextColor(tk.Muted1)
					ui.TextInput(c.Key("mem-ed-title"), &ms.DraftTitle).FillWidth()
				})
				ui.Column(c).Grow(1).Gap(4).Children(func() {
					ui.Text(c, "Description").FontSize(11.5).FontWeight(500).TextColor(tk.Muted1)
					ui.TextInput(c.Key("mem-ed-desc"), &ms.DraftDesc).FillWidth()
				})
			})

			// Side-by-side Markdown Editor + Live Preview
			ui.Row(c.Key("mem-split-edit")).FillWidth().Gap(12).AlignItems(ui.Stretch).Children(func() {
				ui.Column(c).Grow(1).Gap(6).Children(func() {
					ui.Text(c, "Markdown Source").FontSize(11.5).FontWeight(500).TextColor(tk.Muted1)
					ui.TextArea(c.Key("mem-ed-body"), &ms.DraftBody).
						FillWidth().
						Height(320).
						Placeholder("Write memory notes in Markdown...")
				})

				ui.Column(c).Grow(1).Gap(6).Children(func() {
					ui.Text(c, "Live Preview").FontSize(11.5).FontWeight(500).TextColor(tk.Muted1)
					applyCardChrome(
						ui.Column(c.Key("mem-preview-box")).
							FillWidth().
							MinHeight(320).
							Padding(14),
						tk,
					).Children(func() {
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
