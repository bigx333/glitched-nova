package thread

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/hostplace"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// HomeStarter is one prompt shortcut of a new chat, on the desktop and the
// phone. Clicking it only fills the composer with Prompt.
type HomeStarter struct {
	Key, Icon, Title, Hint, Prompt string
}

// HomeStarters derives up to four starters from real state. A starter whose
// data does not exist is left out.
func HomeStarters(st *state.AppState, proj *protocol.Project) []HomeStarter {
	var out []HomeStarter
	if recent := HomeRecentThreads(st, 1); len(recent) > 0 {
		th := recent[0]
		where := ""
		if b := strings.TrimSpace(th.Branch); b != "" {
			where = " on " + b
		}
		out = append(out, HomeStarter{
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
		out = append(out, HomeStarter{
			Key:    "review-pulls",
			Icon:   "arrow.triangle.pull",
			Title:  "Review pull requests",
			Hint:   hint,
			Prompt: "Review the open pull requests in " + proj.Name + ":\n- " + strings.Join(refs, "\n- ") + "\n\nFor each one, list the risks and what to fix before merging.",
		})
	}
	if is, ok := homeTopIssue(st, proj.ID); ok {
		ref := cmp.Or(is.Code, fmt.Sprintf("#%d", is.Number))
		out = append(out, HomeStarter{
			Key:    "top-issue",
			Icon:   "circle.dashed",
			Title:  "Pick up " + ref,
			Hint:   is.Title,
			Prompt: fmt.Sprintf("Pick up %s: %s. Read the issue, propose a plan, then implement it.", ref, is.Title),
		})
	}
	out = append(out, HomeStarter{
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

// HomeRecentShown is how many threads "Jump back in" shows.
const HomeRecentShown = 3

// HomeRecentThreads returns up to n live threads, most recent activity first.
func HomeRecentThreads(st *state.AppState, n int) []protocol.Thread {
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
	var best protocol.Issue
	found := false
	for _, is := range st.Issues {
		if is.ProjectID != projectID || is.ArchivedAt != nil || closed[is.StateID] {
			continue
		}
		if !found || rank(is.Priority) < rank(best.Priority) || (rank(is.Priority) == rank(best.Priority) && is.Position < best.Position) {
			best, found = is, true
		}
	}
	return best, found
}

func renderHomeStarters(cs *composerState, starters []HomeStarter) {
	if len(starters) == 0 {
		return
	}
	ui.Row().Key("home-starters").
		Style(style.Width(style.Fill), style.Gap(theme.Space8), style.Wrap(true), style.Justify(style.Center)).
		Children(func() {
			for _, item := range starters {
				tone := theme.ToneAccent
				switch item.Key {
				case "review-pulls":
					tone = theme.ToneSuccess
				case "top-issue":
					tone = theme.ToneWarning
				case "explain":
					tone = theme.ToneInfo
				}
				b := theme.ButtonFrame("home-starter-"+item.Key, theme.ButtonSecondary, theme.SizeLarge, false).
					Style(style.Background(style.Transparent), style.Gap(theme.Space8),
						style.Hover(style.BorderColor(style.Palette.BorderStrong), style.Background(style.Palette.SurfaceHover))).
					Label(item.Title).
					Tooltip(item.Hint)
				b.OnClick(func() {
					cs.Draft.Set(item.Prompt)
					ui.Flush()
					if cs.Editor.Valid() {
						cs.editor.caretToEnd()
						cs.Editor.Focus()
					}
				})
				b.Children(func() {
					ui.Dynamic(func() { theme.Icon(item.Icon, theme.IconControl, theme.Current().Tone(tone).Ink) })
					theme.Label(theme.SmallStrong, item.Title, style.Color{}).Style(style.TextColor(style.Palette.Text), style.SingleLine(true))
				})
			}
		})
}

func homeSection(title string, trailing func()) {
	ui.Row().Style(style.Width(style.Fill), style.Height(theme.RowHeight), style.Padding(0, theme.Space4), style.Align(style.Center), style.Gap(theme.Space8)).Children(func() {
		theme.Label(theme.Title, title, style.Color{})
		ui.Box().Style(style.Grow(1))
		trailing()
	})
	theme.Divider()
}

func renderHomeJumpBackIn(st *state.AppState, threads []protocol.Thread) {
	if len(threads) == 0 {
		return
	}
	now := ui.Current().Now()
	ui.Column().Key("home-recent").Style(style.Width(style.Fill), style.Gap(theme.Space2)).Children(func() {
		homeSection("Jump back in", func() {
			theme.ButtonFrame("home-all-threads", theme.ButtonGhost, theme.SizeCompact, false).
				Style(style.Gap(theme.Space4), style.Padding(0, theme.Space4)).
				Label("View all threads").
				OnClick(func() { st.Navigate(state.Route{Kind: state.RouteThreads}) }).
				Children(func() {
					theme.Label(theme.SmallStrong, "View all", style.Palette.TextMuted)
					theme.Icon("arrow.right", 12, style.Palette.TextMuted)
				})
		})
		for _, th := range threads {
			meta := homeThreadMeta(st, th)
			title := homeThreadTitle(th)
			row := theme.ListRow("home-recent-"+th.ID, theme.ListRowSpec{Height: 36}).
				Style(style.Gap(theme.Space12), style.Padding(0, theme.Space8)).
				Label(hostplace.RowLabel(st, th, "Open "+title)).
				Tooltip(title + "\n" + meta)
			row.OnClick(func() { st.OpenOrFocusThread(th.ID) })
			row.Children(func() {
				homeStatusGlyph(th)
				theme.Label(theme.BodyStrong, title, style.Color{}).Style(style.SingleLine(true), style.Basis(0), style.Grow(1.35), style.MinWidth(0))
				ui.Row().Style(style.Basis(0), style.Grow(1), style.MinWidth(0), style.Gap(theme.Space6), style.Align(style.Center)).Children(func() {
					icon := "folder"
					if th.Branch != "" {
						icon = "arrow.triangle.branch"
					}
					theme.Icon(icon, 12, style.Palette.TextMuted)
					theme.Label(theme.Small, meta, style.Palette.TextMuted).Style(style.SingleLine(true), style.Shrink(1), style.MinWidth(0))
					hostplace.Mark(st, th)
				})
				ui.Row().Style(style.Width(82), style.Justify(style.End), style.Gap(theme.Space6), style.NoShrink(true), style.Overflow(style.Clip)).Children(func() {
					if ds := th.DiffStat; ds != nil && (ds.Additions != 0 || ds.Deletions != 0) {
						theme.Readout.Apply(ui.Text(fmt.Sprintf("+%d", ds.Additions))).Style(style.TextColor(func() style.Color { return theme.Current().DiffAdd }), style.SingleLine(true))
						theme.Readout.Apply(ui.Text(fmt.Sprintf("−%d", ds.Deletions))).Style(style.TextColor(func() style.Color { return theme.Current().DiffDel }), style.SingleLine(true))
					}
				})
				theme.Label(theme.Readout, state.FormatRelativeAgo(now, homeThreadActivity(th)), style.Palette.TextMuted).
					Style(style.Width(70), style.TextAlign(style.End), style.SingleLine(true), style.NoShrink(true))
			})
		}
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

// homeStatusGlyph draws the 16px status column the sidebar uses: a wave
// while running, amber when it needs you, danger when failed, a check when
// settled, and a hollow dot otherwise.
func homeStatusGlyph(th protocol.Thread) {
	ui.Box().Style(style.Width(theme.IconRow), style.Height(theme.IconRow), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).Children(func() {
		switch {
		case th.AtWork():
			theme.Activity(14, th.Status != protocol.ThreadStatusBackground)
		case th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting:
			theme.Lamp(style.Palette.Warning)
		case th.Status == protocol.ThreadStatusError:
			theme.Lamp(style.Palette.Danger)
		case th.Settled:
			theme.Icon("checkmark", 12, style.Palette.TextMuted)
		default:
			ui.Box().Style(style.Width(7), style.Height(7), style.Radius(theme.PillRadius), style.BorderWidth(theme.HairlineWidth), style.BorderColor(func() style.Color { return theme.Current().TextMuted }))
		}
	})
}

// HomeSetupStep is one row of the first-run checklist.
type HomeSetupStep struct {
	Key, Icon, Title, Hint string
	Done                   bool
	Do                     func()
}

// UnansweredStep stands in place of the setup and the projects of a machine that
// didn't tell the hub what projects it has. It asks again.
func UnansweredStep(st *state.AppState, hostID string, run state.RunCall) (step HomeSetupStep, ok bool) {
	return HomeSetupStep{
		Key: "unanswered", Icon: "arrow.clockwise",
		Title: "The machine didn't answer", Hint: "Projects on " + st.HostDisplayName(hostID) + " don't show. Try again",
		Do: func() { st.ReadProjects(run) },
	}, st.ProjectsUnanswered(hostID)
}

// HomeSetupSteps are the steps that the machine hostID still needs, and those
// that are done. The functions do what the steps say.
func HomeSetupSteps(st *state.AppState, hostID string, addProject, connectProvider, write func()) []HomeSetupStep {
	providerReady := slices.ContainsFunc(groupedProvidersForHost(st, hostID), func(g providerModelGroup) bool {
		return g.Available && g.Authenticated
	})
	return []HomeSetupStep{
		{
			Key: "project", Icon: "folder.badge.plus",
			Title: "Add a project", Hint: "Point Nova at a folder or a git repository",
			Done: len(st.ProjectsForHost(hostID)) > 0, Do: addProject,
		},
		{
			Key: "provider", Icon: "cpu",
			Title: "Connect a provider", Hint: "Sign in to a coding agent CLI",
			Done: providerReady, Do: connectProvider,
		},
		{
			Key: "thread", Icon: "bubble.left.and.bubble.right",
			Title: "Start a thread", Hint: "Describe a task in the composer",
			Done: len(st.Threads) > 0, Do: write,
		},
	}
}

func homeSetupSteps(st *state.AppState, cs *composerState) []HomeSetupStep {
	return HomeSetupSteps(st, cs.HostID.Get(), func() {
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
	}, func() { st.Navigate(state.Route{Kind: state.RouteSettings, Section: "models"}) }, func() {
		if cs.Editor.Valid() {
			cs.Editor.Focus()
		}
	})
}

func renderHomeSetup(steps []HomeSetupStep) {
	ui.Column().Key("home-setup").Style(style.Width(style.Fill), style.Gap(theme.Space2)).Children(func() {
		homeSection("Get started", func() {
			done := 0
			for _, step := range steps {
				if step.Done {
					done++
				}
			}
			theme.Label(theme.Readout, fmt.Sprintf("%d of %d", done, len(steps)), style.Palette.TextMuted)
			ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4)).Children(func() {
				for _, step := range steps {
					col := style.Palette.BorderStrong
					if step.Done {
						col = style.Palette.Success
					}
					ui.Box().Style(style.Width(theme.Space16), style.Height(theme.Space4), style.Radius(theme.InnerRadius), style.Background(col))
				}
			})
		})
		for _, step := range steps {
			renderHomeStep(step)
		}
	})
}

func renderHomeStep(step HomeSetupStep) {
	row := theme.ListRow("home-setup-"+step.Key, theme.ListRowSpec{Height: theme.RowHeightTwoLine}).
		Style(style.Padding(0, theme.Space8), style.Gap(theme.Space12)).
		Label(step.Title)
	if step.Do != nil {
		row.OnClick(step.Do)
	}
	row.Children(func() {
		icon, tone := step.Icon, theme.ToneAccent
		titleCol := style.Palette.Text
		if step.Key == "project" {
			tone = theme.ToneInfo
		}
		if step.Done {
			icon, tone, titleCol = "checkmark", theme.ToneSuccess, style.Palette.TextMuted
		}
		ui.Dynamic(func() {
			tint := theme.Current().Tone(tone)
			ui.Box().Style(
				style.Width(theme.SizeDefault.Height()), style.Height(theme.SizeDefault.Height()),
				style.Radius(theme.ControlRadius), style.Align(style.Center), style.Justify(style.Center),
				style.NoShrink(true), style.Background(tint.Soft),
			).Children(func() { theme.Icon(icon, theme.IconRow, tint.Ink) })
		})
		title := theme.Label(theme.BodyStrong, step.Title, titleCol).Style(style.SingleLine(true))
		if title.Style(style.NoShrink(true)); step.Key != "unanswered" { // which is alone
			title.Style(style.Width(148))
		}
		theme.Label(theme.Small, step.Hint, style.Palette.TextMuted).Style(style.SingleLine(true), style.Grow(1), style.MinWidth(0), style.Shrink(1))
		if step.Done {
			theme.Label(theme.Readout, "Done", style.Palette.TextMuted).Style(style.SingleLine(true), style.NoShrink(true))
		} else {
			theme.Icon("chevron.right", 12, style.Palette.TextMuted)
		}
	})
}
