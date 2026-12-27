package pages

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

type memoryPageState struct {
	ScopeFilter   *ui.Signal[string] // "" | "user" | "project_user" | "project"
	ShowForgotten *ui.Signal[bool]
	Search        *ui.Signal[string]

	SelectedID *ui.Signal[string]
	drafts     map[string]*memoryDraft // By topic.

	ListScroll   *ui.ScrollState
	DetailScroll *ui.ScrollState
	SearchEl     ui.Element
}

func newMemoryPageState() memoryPageState {
	return memoryPageState{
		ScopeFilter:   ui.NewSignal(""),
		ShowForgotten: ui.NewSignal(false),
		Search:        ui.NewSignal(""),
		SelectedID:    ui.NewSignal(""),
		ListScroll:    ui.NewScrollState(),
		DetailScroll:  ui.NewScrollState(),
	}
}

func ensureMemoryState(ms *memoryPageState) {
	if ms.ScopeFilter == nil {
		ms.ScopeFilter = ui.NewSignal("")
	}
	if ms.ShowForgotten == nil {
		ms.ShowForgotten = ui.NewSignal(false)
	}
	if ms.Search == nil {
		ms.Search = ui.NewSignal("")
	}
	if ms.SelectedID == nil {
		ms.SelectedID = ui.NewSignal("")
	}
	if ms.ListScroll == nil {
		ms.ListScroll = ui.NewScrollState()
	}
	if ms.DetailScroll == nil {
		ms.DetailScroll = ui.NewScrollState()
	}
}

// memoryDraft is a topic as it is being edited. It stays while other topics
// are open, so nothing typed is lost on the way.
type memoryDraft struct {
	Title, Desc, Body *ui.Signal[string]
	project           *ui.Signal[string]
	base              protocol.MemoryTopic // The topic that the edit began from.
	isNew             bool                 // The hub doesn't have it yet.
}

func (d *memoryDraft) modified() bool {
	return d.Title.Peek() != d.base.Title || d.Desc.Peek() != d.base.Description || d.Body.Peek() != d.base.Body
}

// follow takes over what the hub has, unless something was typed: then the
// text stays with the topic it began from, so that saving notices the other.
func (d *memoryDraft) follow(t protocol.MemoryTopic) {
	if d.isNew || d.modified() {
		return
	}
	d.base = t
	d.Title.Set(t.Title)
	d.Desc.Set(t.Description)
	d.Body.Set(t.Body)
}

// Draft returns what is being edited of topic t.
func (ms *memoryPageState) Draft(t protocol.MemoryTopic) *memoryDraft {
	if ms.drafts == nil {
		ms.drafts = make(map[string]*memoryDraft)
	}
	d := ms.drafts[t.ID]
	if d == nil {
		d = &memoryDraft{Title: ui.NewSignal(t.Title), Desc: ui.NewSignal(t.Description), Body: ui.NewSignal(t.Body), project: ui.NewSignal(t.ProjectID), base: t}
		ms.drafts[t.ID] = d
	}
	return d
}

func anyProject(protocol.Project) bool { return true }

// setProject has a topic that isn't saved yet be for another project.
func (d *memoryDraft) setProject(st *state.AppState, id string) {
	d.project.Set(id)
	d.base.ProjectID = id
	if i := slices.IndexFunc(st.MemoryTopics, func(t protocol.MemoryTopic) bool { return t.ID == d.base.ID }); i >= 0 {
		st.MemoryTopics[i].ProjectID = id
		st.Touch(state.DomainData)
	}
}

// unsaved names the topics with unsaved edits.
func (ms *memoryPageState) unsaved() []string {
	var out []string
	for _, d := range ms.drafts {
		if d.modified() {
			out = append(out, nonEmpty(d.Title.Peek(), "Untitled topic"))
		}
	}
	return out
}

// setMemoryTopic puts what the hub answered in the list, and returns whether
// it answered with a topic.
func setMemoryTopic(st *state.AppState, t protocol.MemoryTopic) bool {
	if t.ID == "" {
		return false
	}
	if i := slices.IndexFunc(st.MemoryTopics, func(x protocol.MemoryTopic) bool { return x.ID == t.ID }); i >= 0 {
		st.MemoryTopics[i] = t
	}
	st.Touch(state.DomainData)
	return true
}

// saveMemoryDraft saves d as the topic id. force replaces whatever is there.
func saveMemoryDraft(st *state.AppState, ms *memoryPageState, id string, d *memoryDraft, force bool) {
	if d.isNew && d.base.Scope != protocol.MemoryScopeUser && !slices.ContainsFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == d.base.ProjectID }) {
		d.setProject(st, likelyProject(st, anyProject, "", "")) // Its project is gone.
	}
	sent := d.base
	sent.ID = id
	sent.Title, sent.Description, sent.Body = d.Title.Peek(), d.Desc.Peek(), d.Body.Peek()
	params := protocol.MemorySaveParams{
		ID:             id,
		Scope:          sent.Scope,
		ProjectID:      sent.ProjectID,
		File:           sent.File,
		Title:          strings.TrimSpace(sent.Title),
		Description:    strings.TrimSpace(sent.Description),
		Body:           sent.Body,
		SourceThreadID: sent.SourceThreadID,
	}
	if !d.isNew && !force {
		params.BaseUpdatedAt = &d.base.UpdatedAt
	}
	var saved protocol.MemoryTopic
	runRPC(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodMemorySave, params, &saved)
	}, func(err error) {
		if isConflict(err) {
			st.Modal = &state.ModalState{
				Kind:         "confirm",
				Title:        fmt.Sprintf("%q has changed", nonEmpty(params.Title, params.File)),
				Body:         "The topic was changed or removed since you began to edit, by an agent or in another window. Replace it with yours, or keep both?",
				ConfirmLabel: "Replace",
				Danger:       true,
				OnConfirm:    func() { saveMemoryDraft(st, ms, id, d, true) },
				AltLabel:     "Keep Both",
				OnAlt: func() {
					mine := newMemoryTopic(st, ms, sent.Scope, sent.ProjectID)
					mine.Title, mine.Description, mine.Body = sent.Title+" (my version)", sent.Description, sent.Body
					addMemoryTopic(st, ms, mine)
					delete(ms.drafts, id) // Shows what the hub has.
					saveMemoryDraft(st, ms, mine.ID, ms.Draft(mine), false)
				},
			}
			st.Touch(state.DomainModal)
			return
		}
		if err != nil {
			st.PushToast(state.ToastError, "Memory not saved", err.Error())
			return
		}
		d.isNew = false
		if !setMemoryTopic(st, saved) {
			saved = sent
			setMemoryTopic(st, saved)
		}
		// What was typed since stays, as an edit of what was saved.
		if d.Title.Peek() == sent.Title && d.Desc.Peek() == sent.Description && d.Body.Peek() == sent.Body {
			d.Title.Set(saved.Title)
			d.Desc.Set(saved.Description)
			d.Body.Set(saved.Body)
		}
		d.base = saved
		st.PushToast(state.ToastSuccess, "Memory saved", saved.Title)
	})
}

// newMemoryTopic returns a topic with a file name that none in the list has.
func newMemoryTopic(st *state.AppState, ms *memoryPageState, scope protocol.MemoryScope, projectID string) protocol.MemoryTopic {
	now := time.Now()
	file := ""
	for n := len(st.MemoryTopics) + 1; file == "" || slices.ContainsFunc(st.MemoryTopics, func(t protocol.MemoryTopic) bool { return t.File == file }); n++ {
		file = fmt.Sprintf("topic-%d.md", n)
	}
	return protocol.MemoryTopic{ID: nextLocalID("mem"), Scope: scope, ProjectID: projectID, File: file, CreatedAt: now, UpdatedAt: now}
}

// addMemoryTopic shows a topic that the hub doesn't have yet.
func addMemoryTopic(st *state.AppState, ms *memoryPageState, t protocol.MemoryTopic) {
	st.MemoryTopics = append([]protocol.MemoryTopic{t}, st.MemoryTopics...)
	ms.Draft(t).isNew = true
	ms.SelectedID.Set(t.ID)
	st.Touch(state.DomainData)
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
	ensureMemoryState(ms)

	filtered := ui.NewMemoFunc(func() []protocol.MemoryTopic {
		st.Track(state.DomainData)
		return filterMemoryTopics(st.MemoryTopics, ms)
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
		listed := make(map[string]bool, len(st.MemoryTopics))
		for _, t := range st.MemoryTopics {
			listed[t.ID] = true
			if d := ms.drafts[t.ID]; d != nil {
				d.follow(t)
			}
		}
		for id, d := range ms.drafts {
			if d.isNew && !listed[id] {
				st.MemoryTopics = append([]protocol.MemoryTopic{d.base}, st.MemoryTopics...)
				st.Touch(state.DomainData)
			}
		}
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
						return fmt.Sprintf("%d", countMemory(st.MemoryTopics, scope, ms.ShowForgotten.Get()))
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
				scope := protocol.MemoryScopeUser
				if sf := ms.ScopeFilter.Peek(); sf != "" {
					scope = protocol.MemoryScope(sf)
				}
				projectID := ""
				if scope != protocol.MemoryScopeUser {
					if projectID = likelyProject(st, anyProject, "", ""); projectID == "" {
						st.PushToast(state.ToastWarning, "No project yet", "A topic for a project needs one. Add a project first.")
						return
					}
				}
				topic := newMemoryTopic(st, ms, scope, projectID)
				topic.Title = "Untitled Memory Topic"
				topic.Description = "Local agent preference or note"
				topic.Body = "## Key Context\n\n- Add persistent guidance here.\n"
				addMemoryTopic(st, ms, topic)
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
										theme.Small.Apply(ui.Text(memoryScopeLabel(topic.Scope))).Style(style.TextColor(func() style.Color { return pal.Get().TextFaint }), style.SingleLine(true))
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
	findTopic := func() *protocol.MemoryTopic {
		for i := range st.MemoryTopics {
			if st.MemoryTopics[i].ID == tid {
				return &st.MemoryTopics[i]
			}
		}
		return nil
	}
	topic := findTopic()
	if topic == nil {
		return
	}
	draft := ms.Draft(*topic)
	// setForgotten answers at once, and goes by what the hub says then.
	setForgotten := func(method string, forgotten bool) {
		t := findTopic()
		if t == nil {
			return
		}
		before := *t
		t.Forgotten, t.ForgottenAt = forgotten, nil
		if forgotten {
			now := time.Now()
			t.ForgottenAt = &now
		}
		st.Touch(state.DomainData)
		var res protocol.MemoryTopic
		runRPC(st, func(ctx context.Context) error {
			return st.Backend.Call(ctx, method, protocol.IDParams{ID: tid}, &res)
		}, func(err error) {
			if err != nil {
				setMemoryTopic(st, before)
				st.PushToast(state.ToastError, "Memory not changed", err.Error())
				return
			}
			if draft.base.UpdatedAt.Equal(before.UpdatedAt) && res.ID != "" {
				draft.base.UpdatedAt = res.UpdatedAt // Not somebody else's change.
			}
			setMemoryTopic(st, res)
		})
	}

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
						setForgotten(protocol.MethodMemoryRestore, false)
						st.PushToast(state.ToastSuccess, "Memory restored", topic.Title)
					})
				}, func() {
					subtleActionButton("mem-forget-btn", "trash", "Forget", true, func() {
						setForgotten(protocol.MethodMemoryForget, true)
						st.PushToast(state.ToastInfo, "Memory forgotten", "Enable 'Show forgotten' to undo/restore.")
					})
				})
				primaryActionButton("mem-save-btn", "checkmark", "Save", func() {
					saveMemoryDraft(st, ms, tid, draft, false)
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
						label := memoryScopeLabel(topic.Scope)
						if topic.Scope != protocol.MemoryScopeUser {
							label += " · " + projectName(st, draft.project.Get())
						}
						return label
					})).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
					// Until it is saved it can go to another project.
					if draft.isNew && topic.Scope != protocol.MemoryScopeUser {
						renderProjectChoice(st, "mem-new-project", draft.project, func(protocol.Project) string { return "" }, "", func(id string) {
							draft.setProject(st, id)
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
	showForgotten := ms.ShowForgotten.Get()
	scopeFilter := ms.ScopeFilter.Get()
	search := ms.Search.Get()
	out := make([]protocol.MemoryTopic, 0, len(topics))
	for _, t := range topics {
		if t.Forgotten && !showForgotten {
			continue
		}
		if scopeFilter != "" && string(t.Scope) != scopeFilter {
			continue
		}
		if !matchesQuery(search, t.Title, t.Description, t.File, t.Body) {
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
