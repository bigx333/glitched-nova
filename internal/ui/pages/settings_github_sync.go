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
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// issueSyncForm is what the user sees before the issues of a project sync with
// GitHub. Only one is open at a time.
type issueSyncForm struct {
	project  *ui.Signal[string] // "" when it is closed
	rev      *ui.Signal[int]
	offer    *protocol.GitHubSyncOffer
	problem  string
	busy     bool
	stopping *ui.Signal[string] // the project whose sync is being turned off
	requests map[string]int     // see request
	asked    int                // which answer it waits for
	existing *ui.Signal[int]    // 1 for the issues from before too
}

func newIssueSyncForm() *issueSyncForm {
	return &issueSyncForm{project: ui.NewSignal(""), rev: ui.NewSignal(0), existing: ui.NewSignal(0), stopping: ui.NewSignal(""), requests: map[string]int{}}
}

// request counts a request about a project's sync. What it returns reports
// whether the project had no other since, as an older answer says nothing.
func (f *issueSyncForm) request(pid string) (latest func() bool) {
	f.requests[pid]++
	n := f.requests[pid]
	return func() bool { return f.requests[pid] == n }
}

func (f *issueSyncForm) bump() { f.rev.Set(f.rev.Peek() + 1) }

func (f *issueSyncForm) close() {
	f.asked++
	f.offer, f.problem, f.busy = nil, "", false
	f.project.Set("")
}

// starting reports whether the hub may be turning a sync on. That can't be
// taken back, so the form stays until the answer.
func (f *issueSyncForm) starting() bool { return f.busy && f.offer != nil }

// open asks the hub what would go over. It turns nothing on.
func (f *issueSyncForm) open(st *state.AppState, pid string) {
	f.close()
	f.existing.Set(0)
	f.busy = true
	f.project.Set(pid)
	f.bump()
	asked := f.asked
	var offer protocol.GitHubSyncOffer
	runRPCWithTimeout(st, time.Minute, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodProjectGitHubSyncOffer, protocol.GitHubSyncParams{ProjectID: pid}, &offer)
	}, func(err error) {
		if asked != f.asked {
			return
		}
		if f.busy = false; err != nil && strings.Contains(err.Error(), "unknown RPC method") {
			f.problem = "The hub runs an older version of Nova, which can't sync issues. Update it first."
		} else if err != nil {
			f.problem = err.Error()
		} else {
			f.offer = &offer
		}
		f.bump()
	})
}

func (f *issueSyncForm) start(st *state.AppState, pid string) {
	if f.busy || f.offer == nil {
		return
	}
	f.busy, f.problem = true, ""
	f.bump()
	asked, o := f.asked, f.offer
	p := protocol.GitHubSyncStartParams{ProjectID: pid, RepoID: o.RepoID, Private: o.Private, Account: o.Account, Existing: f.existing.Peek() == 1}
	var proj protocol.Project
	latest := f.request(pid)
	runRPCWithTimeout(st, time.Minute, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodProjectGitHubSyncStart, p, &proj)
	}, func(err error) {
		if err == nil && latest() {
			setIssueSync(st, pid, proj.GitHubIssues)
		}
		if asked != f.asked {
			return
		}
		if err == nil {
			f.close()
			return
		}
		f.busy, f.offer, f.problem = false, nil, err.Error()
		f.bump()
		askIssueSync(st, pid, latest)
	})
}

func (f *issueSyncForm) stop(st *state.AppState, pid string) {
	if f.stopping.Peek() != "" {
		return
	}
	f.stopping.Set(pid)
	var proj protocol.Project
	latest := f.request(pid)
	runRPCWithTimeout(st, time.Minute, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodProjectGitHubSyncStop, protocol.GitHubSyncParams{ProjectID: pid}, &proj)
	}, func(err error) {
		f.stopping.Set("")
		if err != nil {
			st.PushToast(state.ToastError, "The sync with GitHub may still be on", err.Error())
			askIssueSync(st, pid, latest)
			return
		}
		if latest() {
			setIssueSync(st, pid, proj.GitHubIssues)
		}
	})
}

// askIssueSync asks whether the sync is on, after a request without a clear
// end. It belongs to that request, so a newer one outdates both.
func askIssueSync(st *state.AppState, pid string, latest func() bool) {
	var list protocol.ProjectListResult
	runRPCWithTimeout(st, time.Minute, func(ctx context.Context) (err error) {
		list, err = st.Backend.ListProjects(ctx, protocol.ProjectListParams{})
		return err
	}, func(err error) {
		if i := slices.IndexFunc(list.Projects, func(p protocol.Project) bool { return p.ID == pid }); err == nil && i >= 0 && latest() {
			setIssueSync(st, pid, list.Projects[i].GitHubIssues)
		}
	})
}

func setIssueSync(st *state.AppState, pid string, g *protocol.GitHubIssueSync) {
	if i := slices.IndexFunc(st.Projects, func(p protocol.Project) bool { return p.ID == pid }); i >= 0 {
		st.Projects[i].GitHubIssues = g
	}
	st.Touch(state.DomainData)
}

func issueSyncText(g protocol.GitHubIssueSync) string {
	if g.Enabled {
		return "On with " + g.Repo + ", as " + g.Account + ". Turning it off keeps all issues on both sides."
	}
	return "Keeps titles, descriptions, labels, comments and open or closed the same on both sides. While it is off, nothing is read from GitHub's issues or sent there."
}

// issueSyncTerms are what the user agrees to with the sync.
func issueSyncTerms(o protocol.GitHubSyncOffer, existing bool) []string {
	visible := "public"
	if o.Private {
		visible = "private"
	}
	out := []string{o.Repo + " is " + visible + " on GitHub. The hub writes there as " + o.Account + "."}
	issues, comments := func(n int) string { return plural(n, "issue", "issues") }, func(n int) string { return plural(n, "comment", "comments") }
	if existing {
		atLeast := ""
		if o.MoreThere {
			atLeast = "at least "
		}
		out = append(out, fmt.Sprintf("Right away, %s and %s go from Nova to GitHub, and %s%s and %s come from GitHub to Nova. Issues that are closed already stay where they are.",
			issues(o.IssuesHere), comments(o.CommentsHere), atLeast, issues(o.IssuesThere), comments(o.CommentsThere)))
	} else {
		out = append(out, "Issues from before stay where they are, with their comments.")
	}
	if o.Linked > 0 {
		out = append(out, "Also, "+issues(o.Linked)+" that synced before will sync again, with all that changed since, on both sides.")
	}
	return append(out, "From then on, all new issues in this project go to GitHub, and all comments on synced issues, with the names of their authors. That includes what agents write.")
}

// renderIssueSyncCard builds the switch for a project, and under it what the
// user has to know before it goes on.
func renderIssueSyncCard(st *state.AppState, f *issueSyncForm, pid, title string, q func() string, pal *ui.Memo[theme.Palette]) {
	proj, _ := findProject(st, pid)
	now := ui.NewMemo(func() protocol.GitHubIssueSync {
		st.Track(state.DomainData)
		if p, _ := findProject(st, pid); p.GitHubIssues != nil {
			return *p.GitHubIssues
		}
		return protocol.GitHubIssueSync{}
	})
	line := func(role theme.TextStyle, text string, ink func(theme.Palette) style.Color) {
		theme.Label(role, text, style.Color{}).Style(style.Width(style.Fill), style.TextColor(func() style.Color { return ink(pal.Get()) }))
	}
	quiet := func(p theme.Palette) style.Color { return p.TextSecondary }
	warning := func(p theme.Palette) style.Color { return p.Tone(theme.ToneWarning).Ink }
	setCard("proj-github-card-"+pid, func() {
		ui.DynamicOn(now.Get, func(g protocol.GitHubIssueSync) {
			ui.Column().Style(style.Width(style.Fill)).Children(func() {
				settingRowItem("proj-github-"+pid, title, issueSyncText(g), "github issues sync two-way", q, pal, func() {
					on := ui.NewSignal(g.Enabled)
					setSwitch(on).Key("proj-github-switch-" + pid).Label("Sync issues with GitHub: " + proj.Name).OnChange(func() {
						on.Set(g.Enabled) // It changes when the hub says so.
						switch {
						case g.Enabled:
							f.stop(st, pid)
						case f.starting():
						case f.project.Peek() == pid:
							f.close()
						default: // The user has to agree below first.
							f.open(st, pid)
						}
					})
				})
				ui.Show(func() bool { return f.stopping.Get() == pid }, func() {
					ui.Box().Style(style.Width(style.Fill), style.Padding(0, theme.Space16, theme.Space12, theme.Space16)).Children(func() {
						line(theme.Small, "Turning off…", quiet)
					})
				})
				if g.Problem != "" {
					ui.Box().Style(style.Width(style.Fill), style.Padding(0, theme.Space16, theme.Space12, theme.Space16)).Children(func() {
						line(theme.Small, g.Problem, warning)
					})
				}
			})
		})
		ui.Show(func() bool { return f.project.Get() == pid && !now.Get().Enabled }, func() {
			ui.Column().Key("proj-github-form").Style(style.Width(style.Fill), style.Padding(theme.Space16), style.Gap(theme.Space12)).Children(func() {
				ui.DynamicOn(f.rev.Get, func(int) {
					o := f.offer
					if f.busy && o == nil {
						line(theme.Small, "Looking at both sides…", quiet)
						return
					}
					if f.problem != "" {
						line(theme.Small, f.problem, warning)
					}
					if o != nil {
						if !f.busy {
							setSegmented(f.existing, "Only new ones", "Existing ones too")
						}
						ui.DynamicOn(f.existing.Get, func(existing int) {
							ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space8)).Children(func() {
								for _, t := range issueSyncTerms(*o, existing == 1) {
									line(theme.Small, t, quiet)
								}
								if !o.Private {
									line(theme.BodyStrong, "Everybody can read this repository. What you send there can be copied before you delete it.", warning)
								}
							})
						})
					}
					setLine(theme.Space8).Children(func() {
						if o != nil {
							label := "Turn on"
							if !o.Private {
								label = "Turn on and publish"
							}
							setSpecButton("proj-github-start", theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: label, Loading: f.busy, Disabled: f.busy}).
								OnClick(func() { f.start(st, pid) })
						} else {
							setAction("proj-github-again", theme.ButtonSecondary, "arrow.clockwise", "Check again", func() { f.open(st, pid) })
						}
						if !f.starting() {
							setAction("proj-github-cancel", theme.ButtonGhost, "", "Cancel", f.close)
						}
					})
				})
			})
		})
	})
}

// RenderPhoneIssueSync builds the switches of all projects for a phone.
func (p *Pages) RenderPhoneIssueSync(st *state.AppState, kit *PhoneKit) {
	p.phoneScreen(st, kit, func(q func() string, pal *ui.Memo[theme.Palette]) {
		setGroupTitle("Sync issues with GitHub", nil)
		ui.DynamicOn(func() string {
			st.Track(state.DomainData)
			var ids []string
			for i, label := range projectSwitcherLabels(st.Projects) {
				ids = append(ids, st.Projects[i].ID+"\t"+label)
			}
			return strings.Join(ids, "\n")
		}, func(list string) {
			if list == "" {
				theme.Label(theme.Small, "No projects yet.", style.Color{}).Style(style.TextColor(func() style.Color { return pal.Get().TextSecondary }))
				return
			}
			ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space12)).Children(func() {
				for _, row := range strings.Split(list, "\n") {
					id, label, _ := strings.Cut(row, "\t")
					renderIssueSyncCard(st, p.Settings.issueSync, id, label, q, pal)
				}
			})
		})
	})
}
