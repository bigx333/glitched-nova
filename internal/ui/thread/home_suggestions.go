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
	if recent := homeRecentThreads(st, 1); len(recent) > 0 {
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

func renderHomeStarters(cs *composerState, starters []homeStarter) {
	if len(starters) == 0 {
		return
	}
	ui.Box().Key("home-starters").
		Style(style.Width(style.Fill), style.Columns(style.Repeat(
			len(starters), style.Fr(1))), style.Gap(theme.Space8)).
		Children(func() {
			for _, stItem := range starters {
				s := stItem
				card := theme.CardButton("home-starter-"+s.Key).
					Style(
						style.Padding(theme.Space12),
						style.MinWidth(0),
						style.Background(style.Transparent),
						style.BorderColor(func() style.Color { return theme.Current().Hairline }),
					).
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
					ui.Column().Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(theme.Space4)).Children(func() {
						theme.Icon(s.Icon, theme.IconRow, style.Palette.TextMuted).Style(style.Margin(0, 0, theme.Space4, 0))
						theme.Label(theme.BodyStrong, s.Title, style.Color{}).Style(style.SingleLine(true))
						theme.Label(theme.Small, s.Hint, style.Palette.TextMuted).Style(style.SingleLine(true))
					})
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
