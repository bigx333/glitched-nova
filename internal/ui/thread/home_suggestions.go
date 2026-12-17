package thread

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// homeStarter is one prompt card under the Home composer. Clicking it only
// fills the composer with Prompt.
type homeStarter struct {
	Key, Icon, Title, Hint, Prompt string
}

// homeStarters derives up to four starters from real state. A starter whose
// data does not exist is left out.
func homeStarters(st *state.AppState, proj *protocol.Project) []homeStarter {
	var out []homeStarter
	if recent := homeRecentThreads(st, 1); !st.Sidebar.Open && len(recent) > 0 {
		th := recent[0]
		where := ""
		if b := strings.TrimSpace(th.Branch); b != "" {
			where = " on " + b
		}
		out = append(out, homeStarter{
			Key:    "continue",
			Icon:   "arrow.uturn.forward",
			Title:  "Continue last thread",
			Hint:   homeThreadTitle(th),
			Prompt: fmt.Sprintf("Continue %q%s: check what is done, then finish what is left.", homeThreadTitle(th), where),
		})
	}
	if proj == nil {
		return out
	}
	if pulls := homeOpenPulls(st, proj.ID); len(pulls) > 0 {
		refs := make([]string, 0, len(pulls))
		for _, pr := range pulls {
			refs = append(refs, fmt.Sprintf("#%d %s", pr.Number, pr.Title))
		}
		hint := "1 open in " + proj.Name
		if len(pulls) > 1 {
			hint = fmt.Sprintf("%d open in %s", len(pulls), proj.Name)
		}
		out = append(out, homeStarter{
			Key:    "review-pulls",
			Icon:   "arrow.triangle.pull",
			Title:  "Review pull requests",
			Hint:   hint,
			Prompt: "Review the open pull requests in " + proj.Name + ":\n- " + strings.Join(refs, "\n- ") + "\n\nFor each one, list the risks and what to fix before merging.",
		})
	}
	if is, ok := homeTopIssue(st, proj.ID); ok {
		ref := cmp.Or(is.Code, fmt.Sprintf("#%d", is.Number))
		out = append(out, homeStarter{
			Key:    "top-issue",
			Icon:   "circle.dashed",
			Title:  "Pick up " + ref,
			Hint:   is.Title,
			Prompt: fmt.Sprintf("Pick up %s: %s. Read the issue, propose a plan, then implement it.", ref, is.Title),
		})
	}
	out = append(out, homeStarter{
		Key:    "explain",
		Icon:   "book",
		Title:  "Explain this codebase",
		Hint:   proj.Name,
		Prompt: "Explain how " + proj.Name + " is structured: the main parts, how they fit together, and where to start reading.",
	})
	return out
}

func homeThreadTitle(th protocol.Thread) string {
	return cmp.Or(strings.TrimSpace(th.Title), "Untitled thread")
}

func homeThreadActivity(th protocol.Thread) time.Time {
	if th.LastMessageAt != nil && th.LastMessageAt.After(th.UpdatedAt) {
		return *th.LastMessageAt
	}
	return th.UpdatedAt
}

// homeRecentThreads returns up to n live threads, most recent activity first.
func homeRecentThreads(st *state.AppState, n int) []protocol.Thread {
	if st == nil {
		return nil
	}
	out := make([]protocol.Thread, 0, len(st.Threads))
	for _, th := range st.Threads {
		if th.Archived || (th.Kind != "" && th.Kind != protocol.ThreadKindThread) {
			continue
		}
		out = append(out, th)
	}
	slices.SortStableFunc(out, func(a, b protocol.Thread) int {
		return homeThreadActivity(b).Compare(homeThreadActivity(a))
	})
	return out[:min(n, len(out))]
}

func homeOpenPulls(st *state.AppState, projectID string) []protocol.PullRequest {
	var out []protocol.PullRequest
	for _, pr := range st.Pulls {
		if pr.ProjectID == projectID && pr.State == protocol.PullStateOpen {
			out = append(out, pr)
		}
	}
	return out
}

// homeTopIssue is the project's most urgent open issue: by priority, with no
// priority last, then by board position.
func homeTopIssue(st *state.AppState, projectID string) (protocol.Issue, bool) {
	issues := homeOpenIssues(st, projectID)
	if len(issues) == 0 {
		return protocol.Issue{}, false
	}
	return issues[0], true
}

func homeOpenIssues(st *state.AppState, projectID string) []protocol.Issue {
	closed := map[string]bool{}
	for _, s := range st.IssueStates {
		if s.Category == protocol.IssueCategoryCompleted || s.Category == protocol.IssueCategoryCanceled {
			closed[s.ID] = true
		}
	}
	rank := func(p protocol.IssuePriority) int {
		if p == protocol.IssuePriorityNone {
			return 99
		}
		return int(p)
	}
	var issues []protocol.Issue
	for _, is := range st.Issues {
		if is.ProjectID == projectID && is.ArchivedAt == nil && !closed[is.StateID] {
			issues = append(issues, is)
		}
	}
	slices.SortStableFunc(issues, func(a, b protocol.Issue) int {
		if v := cmp.Compare(rank(a.Priority), rank(b.Priority)); v != 0 {
			return v
		}
		return cmp.Compare(a.Position, b.Position)
	})
	return issues
}

func renderHomeStarters(cs *composerState, starters []homeStarter) {
	if len(starters) == 0 {
		return
	}
	ui.Row().Key("home-starters").
		Style(style.Width(style.Fill), style.Align(style.Center), style.Justify(style.Center), style.Wrap(true), style.Gap(theme.Space8)).
		Children(func() {
			for _, stItem := range starters {
				s := stItem
				card := theme.ButtonFrame("home-starter-"+s.Key, theme.ButtonSecondary, theme.SizeDefault, false).
					Style(style.Radius(theme.PillRadius), style.Gap(theme.Space6), style.Padding(0, theme.Space12)).
					Label(s.Title).
					Tooltip(s.Hint)
				card.OnClick(func() {
					cs.Draft.Set(s.Prompt)
					ui.Flush()
					if cs.Editor.Valid() {
						cs.editor.caretToEnd()
						cs.Editor.Focus()
					}
				})
				card.Children(func() {
					ui.Dynamic(func() {
						p := theme.Current()
						ink := p.Blue
						switch s.Key {
						case "review-pulls":
							ink = p.Green
						case "top-issue":
							ink = p.Amber
						case "continue":
							ink = p.Accent
						}
						theme.Icon(s.Icon, theme.IconControl, p.Tint(ink).Ink)
					})
					theme.Label(theme.SmallStrong, s.Title, style.Color{}).Style(style.SingleLine(true))
				})
			}
		})
}

func renderHomeJumpBackIn(st *state.AppState, threads []protocol.Thread) {
	c := ui.Current()
	if len(threads) == 0 {
		return
	}
	now := c.Now()
	ui.Column().Key("home-recent").Style(style.Width(style.Fill), style.Gap(theme.Space4)).Children(func() {
		theme.SectionLabel(theme.SectionLabelSpec{Title: "Jump back in"}).Style(style.Padding(0, theme.Space4))
		ui.Box().Style(style.Width(style.Fill), style.Columns(style.Repeat(3, style.Fr(1))), style.Gap(theme.Space8)).Children(func() {
			for _, thItem := range threads {
				th := thItem
				id := th.ID
				card := theme.CardButton("home-recent-"+id).
					Style(style.Padding(theme.Space8, theme.Space12, theme.Space8, theme.Space8), style.MinWidth(0)).
					Label("Open " + homeThreadTitle(th))
				card.OnClick(func() {
					st.OpenOrFocusThread(id)
				})
				card.Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(theme.Space2)).Children(func() {
						ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
							homeStatusGlyph(th)
							theme.Label(theme.BodyStrong, homeThreadTitle(th), style.Color{}).Style(style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
						})
						ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space8), style.Padding(0, 0, 0, theme.IconRow+theme.Space8)).Children(func() {
							theme.Label(theme.Small, homeThreadMeta(st, th), style.Palette.TextMuted).Style(style.SingleLine(true), style.Grow(1), style.Shrink(1), style.MinWidth(0))
							theme.Tabular(theme.Small.Apply(ui.Text(state.FormatRelativeAgo(now, homeThreadActivity(th))))).
								Style(style.TextColor(func() style.Color { return theme.Current().TextFaint }), style.SingleLine(true), style.NoShrink(true))
						})
					})
				})
			}
		})
	})
}

func homeThreadMeta(st *state.AppState, th protocol.Thread) string {
	var parts []string
	for _, pr := range st.Projects {
		if pr.ID == th.ProjectID {
			parts = append(parts, pr.Name)
			break
		}
	}
	if b := strings.TrimSpace(th.Branch); b != "" {
		parts = append(parts, b)
	}
	if len(parts) == 0 {
		return "Scratch"
	}
	return strings.Join(parts, " · ")
}

// homeStatusGlyph draws the 16px status column the sidebar uses: a spinner
// while running, amber when it needs you, danger when failed, a check when
// settled, and a hollow dot otherwise.
func homeStatusGlyph(th protocol.Thread) {
	ui.Box().Style(style.Width(theme.IconRow), style.Height(theme.IconRow), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
		switch {
		case th.Status == protocol.ThreadStatusWorking:
			theme.Spinner(12, style.Palette.Accent)
		case th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting:
			theme.Dot(style.Palette.Warning)
		case th.Status == protocol.ThreadStatusError:
			theme.Dot(style.Palette.Danger)
		case th.Settled:
			theme.Icon("checkmark", 12, style.Palette.TextMuted)
		default:
			ui.Box().Style(style.Width(7), style.Height(7), style.Radius(theme.PillRadius), style.BorderWidth(theme.HairlineWidth), style.BorderColor(func() style.Color { return theme.Current().TextMuted }))
		}
	})
}

// homeSetupStep is one row of the first-run checklist.
type homeSetupStep struct {
	Key, Icon, Title, Hint string
	Done                   bool
	Do                     func()
}

func homeSetupSteps(st *state.AppState, cs *composerState) []homeSetupStep {
	hostID := cs.HostID.Get()
	providerReady := slices.ContainsFunc(groupedProvidersForHost(st, hostID), func(g providerModelGroup) bool {
		return g.Available && g.Authenticated
	})
	return []homeSetupStep{
		{
			Key: "project", Icon: "folder.badge.plus",
			Title: "Add a project", Hint: "Point Nova at a folder or a git repository",
			Done: len(st.ProjectsForHost(hostID)) > 0,
			Do: func() {
				st.OpenAddProjectModal(cs.HostID.Peek(), "", func(proj protocol.Project) {
					if proj.ID == "" {
						return
					}
					cs.ProjectID.Set(proj.ID)
					cs.SkipProjectSetup.Set(false)
					cs.UserPickedBranch = false
					cs.WorktreePath.Set("")
					if r := cs.RunOn.Peek(); r == "" || r == "scratch" || r == "existing_worktree" {
						cs.RunOn.Set("worktree")
					}
				})
			},
		},
		{
			Key: "provider", Icon: "cpu",
			Title: "Connect a provider", Hint: "Sign in to a coding agent CLI",
			Done: providerReady,
			Do:   func() { st.Navigate(state.Route{Kind: state.RouteSettings, Section: "models"}) },
		},
		{
			Key: "thread", Icon: "bubble.left.and.bubble.right",
			Title: "Start a thread", Hint: "Describe a task in the composer above",
			Done: len(st.Threads) > 0,
			Do: func() {
				if cs.Editor.Valid() {
					cs.Editor.Focus()
				}
			},
		},
	}
}

func renderHomeSetup(steps []homeSetupStep) {
	ui.Column().Key("home-setup").Style(style.Width(style.Fill), style.Gap(theme.Space4)).Children(func() {
		done := 0
		for _, s := range steps {
			if s.Done {
				done++
			}
		}
		theme.SectionLabel(theme.SectionLabelSpec{Title: "Get started", Count: fmt.Sprintf("%d of %d", done, len(steps))}).Style(style.Padding(0, theme.Space4))
		theme.Card().Style(style.Width(style.Fill), style.Padding(theme.Space4), style.Gap(theme.Space2)).Children(func() {
			for _, step := range steps {
				s := step
				row := theme.ListRow("home-setup-"+s.Key, theme.ListRowSpec{Height: theme.RowHeightTwoLine}).
					Style(style.Padding(0, theme.Space12, 0, theme.Space8), style.Gap(theme.Space12)).
					Label(s.Title)
				row.OnClick(func() {
					if s.Do != nil {
						s.Do()
					}
				})
				row.Children(func() {
					icon, ink := s.Icon, style.Palette.TextMuted
					titleCol := style.Color{}
					if s.Done {
						icon, ink, titleCol = "checkmark", style.Palette.Success, style.Palette.TextMuted
					}
					ui.Box().Style(
						style.Width(theme.SizeCompact.Height()),
						style.Height(theme.SizeCompact.Height()),
						style.Radius(theme.PillRadius),
						style.Align(style.Center),
						style.Justify(style.Center),
						style.NoShrink(true),
						style.Background(func() style.Color {
							p := theme.Current()
							if s.Done {
								return p.Tone(theme.ToneSuccess).Soft
							}
							return p.Hover
						}),
					).
						Children(func() { theme.Icon(icon, 12, ink) })
					ui.Column().Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Gap(theme.Space2)).Children(func() {
						theme.Label(theme.BodyStrong, s.Title, titleCol).Style(style.SingleLine(true))
						theme.Label(theme.Small, s.Hint, style.Palette.TextMuted).Style(style.SingleLine(true))
					})
					if s.Done {
						theme.Small.Apply(ui.Text("Done")).Style(style.TextColor(func() style.Color { return theme.Current().TextFaint }), style.SingleLine(true), style.NoShrink(true))
					} else {
						theme.Icon("chevron.right", 12, style.Palette.TextMuted)
					}
				})
			}
		})
	})
}

// The project rail uses the selected host and project. The main Issues and
// Pull requests pages remain available when there isn't room for a rail.
func renderProjectOverview(st *state.AppState, cs *composerState, size ui.Reader[ui.Size]) {
	// Retain the form across background thread updates and inspector toggles.
	taskTarget, taskTitle := ui.NewSignal(""), ui.NewSignal("")
	available := func() bool {
		st.Track(state.DomainData, state.DomainThreads)
		return size.Get().Width >= 1010 && homeActiveProject(st, cs) != nil
	}
	ui.Watch(available, func(v, _ bool) {
		if st.Sidebar.HomeInspectorAvailable != v {
			st.Sidebar.HomeInspectorAvailable = v
			st.Touch(state.DomainSidebar)
		}
	})
	ui.Show(func() bool { st.Track(state.DomainSidebar); return available() && !st.Sidebar.HomeInspectorHidden }, func() {
		theme.TideGlass(ui.ScrollView().Key("home-overview")).Style(style.Width(288), style.NoShrink(true), style.Height(style.Fill), style.Padding(theme.Space16), style.Gap(theme.Space12)).Children(func() {
			ui.Dynamic(func() {
				st.Track(state.DomainData, state.DomainThreads, state.DomainTheme)
				proj := homeActiveProject(st, cs)
				if proj == nil {
					return
				}
				p := theme.Current()
				ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
					theme.Icon("cube", theme.IconControl, p.AccentInk)
					theme.Label(theme.BodyStrong, proj.Name, p.Text).Style(style.SingleLine(true), style.Shrink(1))
				})
				section := func(title string, count int, route state.RouteKind) {
					theme.Divider()
					theme.ListRow(nil, theme.ListRowSpec{}).Label("Open " + title).OnClick(func() { st.Navigate(state.Route{Kind: route}) }).Children(func() {
						icon := "circle.inset.filled"
						if route == state.RoutePulls {
							icon = "arrow.triangle.pull"
						}
						theme.Icon(icon, theme.IconControl, p.TextMuted)
						theme.Label(theme.BodyStrong, title, p.Text)
						ui.Spacer()
						theme.Label(theme.Mono, fmt.Sprint(count), p.TextMuted)
						theme.Icon("chevron.right", theme.IconControl, p.TextMuted)
					})
				}
				row := func(ref, title string, route state.Route, color style.Color) {
					key := fmt.Sprintf("home-link-%s-%s", route.Kind, route.ID)
					item := theme.ListRow(key, theme.ListRowSpec{Height: theme.RowHeightTwoLine}).Label(ref + " " + title)
					item.OnClick(func() { st.Navigate(route) })
					item.Children(func() {
						icon := "circle.inset.filled"
						if route.Kind == state.RoutePullDetail {
							icon = "arrow.triangle.pull"
						}
						theme.Icon(icon, theme.IconControl, p.Tint(color).Ink)
						ui.Column().Style(style.Gap(theme.Space4), style.Grow(1), style.MinWidth(0)).Children(func() {
							theme.Label(theme.Mono, ref, p.TextMuted).Style(style.SingleLine(true))
							theme.Label(theme.Small, title, p.TextSecondary).Style(style.SingleLine(true))
						})
					})
				}
				renderProjectTasks(st, proj.ID, taskTarget, taskTitle)
				issues := homeOpenIssues(st, proj.ID)
				section("Issues", len(issues), state.RouteIssues)
				for _, is := range issues[:min(5, len(issues))] {
					row(cmp.Or(is.Code, fmt.Sprintf("#%d", is.Number)), is.Title, state.Route{Kind: state.RouteIssueDetail, ID: is.ID}, p.Amber)
				}
				if len(issues) == 0 {
					theme.Label(theme.Small, "No open issues", p.TextMuted)
				}
				pulls := homeOpenPulls(st, proj.ID)
				section("Pull requests", len(pulls), state.RoutePulls)
				for _, pr := range pulls[:min(5, len(pulls))] {
					row(fmt.Sprintf("#%d", pr.Number), pr.Title, state.Route{Kind: state.RoutePullDetail, ID: pr.ID}, p.Green)
				}
				if len(pulls) == 0 {
					theme.Label(theme.Small, "No open pull requests", p.TextMuted)
				}
			})
		})
	})
}

// Tasks belong to threads. Make the destination explicit before adding one.
func renderProjectTasks(st *state.AppState, project string, target, title *ui.Signal[string]) {
	type task struct {
		thread, owner string
		item          protocol.TodoItem
	}
	var tasks []task
	type owner struct{ ID, Label string }
	var owners []owner
	done := 0
	for _, th := range st.Threads {
		if th.ProjectID != project || th.Settled || th.Archived {
			continue
		}
		name := homeThreadTitle(th)
		owners = append(owners, owner{ID: th.ID, Label: name})
		for _, td := range th.Todos {
			if td.Status == "canceled" {
				continue
			}
			if td.Status == "completed" {
				done++
			}
			tasks = append(tasks, task{th.ID, name, td})
		}
	}
	if len(owners) == 0 {
		return
	}
	p := theme.Current()
	theme.Divider()
	theme.ListRow("home-tasks", theme.ListRowSpec{}).Label("Open Tasks").OnClick(func() { st.Navigate(state.Route{Kind: state.RouteThreads}) }).Children(func() {
		theme.Icon("checklist", theme.IconControl, p.TextMuted)
		theme.Label(theme.BodyStrong, "Tasks", p.Text)
		ui.Spacer()
		theme.Label(theme.Mono, fmt.Sprintf("%d / %d", done, len(tasks)), p.TextMuted)
	})
	if len(tasks) > 0 {
		theme.TaskProgress(done, len(tasks))
	}
	for i, t := range tasks[:min(5, len(tasks))] {
		complete := t.item.Status == "completed"
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space6), style.Padding(0, theme.Space6)).Children(func() {
			toggle := theme.ButtonFrame(fmt.Sprintf("home-toggle-%d", i), theme.ButtonGhost, theme.SizeCompact, false).Style(style.Width(20), style.Padding(0)).Label("Toggle " + t.item.Title)
			toggle.Children(func() {
				if complete {
					theme.Icon("checkmark.circle", theme.IconRow, p.SuccessInk)
				} else {
					theme.Icon("circle", theme.IconRow, p.TextMuted)
				}
			})
			toggle.OnClick(func() {
				saveHomeTasks(st, t.thread, func(items []protocol.TodoItem) []protocol.TodoItem {
					for j := range items {
						if items[j].ID == t.item.ID {
							if complete {
								items[j].Status = "pending"
							} else {
								items[j].Status = "completed"
							}
							break
						}
					}
					return items
				})
			})
			ink := p.TextSecondary
			if complete {
				ink = p.TextMuted
			}
			theme.ButtonFrame(fmt.Sprintf("home-link-thread-%s-%d", t.thread, i), theme.ButtonGhost, theme.SizeCompact, false).Style(style.Grow(1), style.Shrink(1), style.MinWidth(0), style.Justify(style.Start), style.Padding(0)).Label(t.owner + " " + t.item.Title).Tooltip(t.owner).OnClick(func() { st.OpenOrFocusThread(t.thread) }).Children(func() {
				theme.Label(theme.Small, t.item.Title, ink).Style(style.SingleLine(true), style.Shrink(1), style.Strikethrough(complete))
			})
		})
	}

	ui.DynamicOn(target.Get, func(id string) {
		if !slices.ContainsFunc(owners, func(o owner) bool { return o.ID == id }) {
			btn := theme.Button("home-add-task", theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "plus", Label: "Add task"}).Style(style.AlignSelf(style.Start))
			btn.PopoverMenuButton(func(m *ui.Menu) {
				for _, owner := range owners {
					m.Item(owner.Label).OnClick(func() { title.Set(""); target.Set(owner.ID) })
				}
			})
			return
		}

		save := func() {
			text := strings.TrimSpace(title.Peek())
			if text == "" {
				return
			}
			target.Set("")
			saveHomeTasks(st, id, func(items []protocol.TodoItem) []protocol.TodoItem {
				return append(items, protocol.TodoItem{ID: fmt.Sprintf("todo-%d", time.Now().UnixNano()), Title: text, Status: "pending"})
			})
		}
		if th, ok := st.FindThread(id); ok {
			theme.Label(theme.Small, homeThreadTitle(*th), p.TextMuted).Style(style.SingleLine(true))
		}
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(theme.Space4)).Children(func() {
			field := theme.Field(title, theme.FieldSpec{}).Placeholder("Task title").OnSubmit(save)
			field.Key("home-task-input").Label("Task title").Style(style.Grow(1), style.MinWidth(0))
			theme.IconButton("checkmark", "Save task", false).OnClick(save)
			theme.IconButton("xmark", "Cancel task", false).OnClick(func() { target.Set("") })
		})
	})
}

func saveHomeTasks(st *state.AppState, id string, update func([]protocol.TodoItem) []protocol.TodoItem) {
	th, ok := st.FindThread(id)
	if !ok || st.Backend == nil {
		return
	}
	before := slices.Clone(th.Todos)
	next := update(slices.Clone(before))
	st.UpdateThreadCopies(id, func(th *protocol.Thread) { th.Todos = slices.Clone(next) })
	st.Touch(state.DomainThreads)
	runBackend(st, func(ctx context.Context) error {
		_, err := st.Backend.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: id, Todos: &next})
		return err
	}, func(err error) {
		if err == nil {
			return
		}
		st.UpdateThreadCopies(id, func(th *protocol.Thread) {
			if slices.Equal(th.Todos, next) {
				th.Todos = slices.Clone(before)
			}
		})
		st.Touch(state.DomainThreads)
		st.PushToast(state.ToastError, "Couldn’t save task", err.Error())
	})
}
