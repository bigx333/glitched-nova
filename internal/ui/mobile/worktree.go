package mobile

import (
	"cmp"
	"slices"
	"strconv"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// WorkPick is where in a project a new chat was told to work. It counts for
// that project on that machine only. What is empty wasn't picked.
type WorkPick struct {
	HostID, ProjectID string
	Mode              string // as ThreadCreateParams.WorktreeMode; "scratch" if no project was picked
	Path              string // of an existing worktree
	Created           int64  // when that was made, in Unix nanoseconds; 0 if it isn't known
	Branch            string // that a new worktree or a sandbox starts from
}

// pickedWork adds what was picked for the project of p to it.
func (s *Shell) pickedWork(st *state.AppState, p protocol.ThreadCreateParams) protocol.ThreadCreateParams {
	pick := s.DraftWork
	if s.DraftSettingsOf != "" || p.ProjectID == "" || pick.ProjectID != p.ProjectID || !st.SameHost(pick.HostID, p.HostID) {
		return p
	}
	p.BaseBranch = pick.Branch
	if !st.IsCloudProviderHost(p.HostID) {
		p.WorktreeMode, p.WorktreePath = pick.Mode, pick.Path
	}
	return p
}

// pickWork changes where the new chat works.
func (s *Shell) pickWork(st *state.AppState, edit func(*WorkPick)) {
	if s.DraftSettingsOf != "" {
		s.forgetPicks()
	}
	p := s.newThreadParams(st)
	if s.DraftWork.ProjectID != p.ProjectID || !st.SameHost(s.DraftWork.HostID, p.HostID) {
		s.DraftWork = WorkPick{HostID: p.HostID, ProjectID: p.ProjectID}
	}
	edit(&s.DraftWork)
	s.touch()
}

// worktreesFor are the existing worktrees that the new chat p can work in.
func worktreesFor(st *state.AppState, p protocol.ThreadCreateParams) []protocol.Worktree {
	return slices.DeleteFunc(st.WorktreesForProject(p.ProjectID), func(wt protocol.Worktree) bool { return !st.SameHost(wt.HostID, p.HostID) })
}

// worktreeGone reports whether the worktree that was picked for the new chat p
// was archived or deleted since. Its folder may still be there, or another
// worktree in its place. The pick stays until the user opens the sheet, so that
// nothing starts elsewhere unseen.
func (s *Shell) worktreeGone(st *state.AppState, p protocol.ThreadCreateParams) bool {
	return p.WorktreeMode == "existing_worktree" && !slices.ContainsFunc(worktreesFor(st, p), func(wt protocol.Worktree) bool {
		return wt.Path == p.WorktreePath && (s.DraftWork.Created == 0 || s.DraftWork.Created == wt.CreatedAt.UnixNano())
	})
}

// draftProject is the project that the new chat works in, or nil.
func (s *Shell) draftProject(st *state.AppState, p protocol.ThreadCreateParams) *protocol.Project {
	if s.currentChatThreadID(st) != "" || p.ProjectID == "" {
		return nil
	}
	projects := st.ProjectsForHost(p.HostID)
	if i := slices.IndexFunc(projects, func(pr protocol.Project) bool { return pr.ID == p.ProjectID }); i >= 0 {
		return &projects[i]
	}
	return nil
}

// workPlace says where in its project the new chat p works. The branch is only
// named when it was picked.
func (s *Shell) workPlace(st *state.AppState, p protocol.ThreadCreateParams) string {
	from := ""
	if picked := s.pickedWork(st, protocol.ThreadCreateParams{HostID: p.HostID, ProjectID: p.ProjectID}).BaseBranch; picked != "" {
		from = "from " + p.BaseBranch
	}
	switch {
	case st.IsCloudProviderHost(p.HostID):
		return strings.TrimSpace("New sandbox " + from)
	case p.WorktreeMode == "worktree":
		return strings.TrimSpace("New worktree " + from)
	case s.worktreeGone(st, p):
		return "The worktree is gone"
	case p.WorktreeMode == "existing_worktree":
		for _, wt := range worktreesFor(st, p) {
			if wt.Path == p.WorktreePath {
				return thread.WorktreeShortName(wt)
			}
		}
	}
	return "Current checkout"
}

// renderWorkButton opens the choice of the worktree and branch of a new chat.
func renderWorkButton(st *state.AppState, s *Shell) {
	btn := ui.Row().Key("mobile-work-btn").
		Style(style.Width(HitMin), style.Height(HitMin), style.Align(style.Center), style.Justify(style.Center), style.Radius(RadiusControl), style.NoShrink(true)).
		Role(ui.RoleButton).
		Label(func() string {
			_ = st.Track(state.DomainThreads, state.DomainData)
			_ = s.track()
			return "Worktree and branch " + s.workPlace(st, s.newThreadParams(st))
		}).
		OnClick(func() {
			mygo.Haptics.Selection()
			p := s.newThreadParams(st)
			if s.worktreeGone(st, p) {
				s.pickWork(st, func(w *WorkPick) { w.Mode, w.Path, w.Created = "", "", 0 })
			}
			s.askProjectGit(st, folderOf(st, p.HostID, p.ProjectID)) // there may be new branches
			s.workSearch.Set("")
			s.workSheet.Set(true)
		})
	PressFill(btn, theme.Palette{}).Children(func() {
		theme.Icon("arrow.triangle.branch", IconRow, style.Palette.TextMuted)
	})
}

// workRowsShown is how many worktrees, and how many branches, the sheet lists.
// The search finds the others.
const workRowsShown = 40

// renderWorkSheet lets a new chat work in a new worktree, the checkout or a
// worktree that is there, and picks the branch that something new starts from.
func renderWorkSheet(st *state.AppState, s *Shell) {
	shown := func() (protocol.ThreadCreateParams, *protocol.Project) {
		_ = st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
		_ = s.track()
		p := s.newThreadParams(st)
		return p, s.draftProject(st, p)
	}
	ui.Watch(func() bool {
		_, proj := shown()
		return s.workSheet.Get() && proj == nil // another chat was opened
	}, func(gone, _ bool) {
		if gone {
			s.workSheet.Set(false)
		}
	})
	Sheet(s.workSheet, SheetSpec{Detents: []float32{0.78}, Title: "Worktree and branch"}, func() {
		ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.Basis(0), style.Gap(12)).Children(func() {
			ui.Show(func() bool {
				p, proj := shown()
				if proj == nil {
					return false
				}
				primary, worktree := thread.BaseBranchMenuGroups(st, proj, s.gitOf(st, p).Branches, p.BaseBranch)
				return len(worktreesFor(st, p))+len(primary)+len(worktree) > 8
			}, func() {
				sheetInset().Children(func() {
					searchField("mobile-work-search", s.workSearch, "Search worktrees and branches…", "Search worktrees and branches")
				})
			})
			ui.ScrollView().Key("mobile-work-scroll").Style(style.Width(style.Fill), style.Grow(1), style.Basis(0)).Children(func() {
				sheetInset().Style(style.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
					ui.Dynamic(func() {
						if p, proj := shown(); proj != nil {
							s.renderWorkChoices(st, p, proj, strings.ToLower(strings.TrimSpace(s.workSearch.Get())))
						}
					})
				})
			})
		})
	})
}

func (s *Shell) renderWorkChoices(st *state.AppState, p protocol.ThreadCreateParams, proj *protocol.Project, query string) {
	git, cloud := s.gitOf(st, p), st.IsCloudProviderHost(p.HostID)
	found := func(texts ...string) bool { return strings.Contains(strings.ToLower(strings.Join(texts, "\n")), query) }
	listed := false
	section := func(key, title string, count int, row func(i int)) {
		if count == 0 {
			return
		}
		listed = true
		groupSection(key, title, "", func() {
			for i := range min(count, workRowsShown) {
				row(i)
			}
			if more := count - workRowsShown; more > 0 {
				GroupRow(key+"-more", GroupRowSpec{Title: strconv.Itoa(more) + " more", Subtitle: "Search to find them", Static: true})
			}
		})
	}
	choice := func(key, icon, title, subtitle string, checked bool, edit func(*WorkPick)) {
		label := title
		if subtitle != "" {
			label += ", " + subtitle
		}
		if checked {
			label += ", selected"
		}
		GroupRow(key, GroupRowSpec{Leading: func() { IconTile(icon, nil) }, Title: title, Subtitle: subtitle, Checked: checked, AccessLabel: label}).OnClick(func() {
			mygo.Haptics.Selection()
			s.pickWork(st, edit)
		})
	}

	ui.Column().Style(style.Width(style.Fill), style.Gap(20)).Children(func() {
		if !cloud {
			modes := []struct{ mode, icon, title, note string }{
				{"worktree", "arrow.triangle.branch", "New worktree", "Isolated git worktree on a new branch"},
				{"checkout", "folder", "Current checkout", "Edit directly in the project's active working tree"},
			}
			if git.OneFolder {
				modes = modes[1:]
			}
			if query == "" {
				section("work-modes", "Work in", len(modes), func(i int) {
					m := modes[i]
					choice("work-"+m.mode, m.icon, m.title, m.note, p.WorktreeMode == m.mode, func(w *WorkPick) { w.Mode, w.Path, w.Created = m.mode, "", 0 })
				})
			}
			wts := slices.DeleteFunc(worktreesFor(st, p), func(wt protocol.Worktree) bool { return !found(thread.WorktreeShortName(wt), wt.Branch, wt.Path) })
			section("work-worktrees", "Existing worktrees", len(wts), func(i int) {
				wt := wts[i]
				note := wt.Path
				if wt.Branch != "" {
					note = wt.Branch + "\n" + note
				}
				if wt.Dirty {
					note = "Uncommitted changes · " + note
				}
				choice("work-wt-"+cmp.Or(wt.ID, wt.Path), "folder", thread.WorktreeShortName(wt), note, p.WorktreeMode == "existing_worktree" && p.WorktreePath == wt.Path,
					func(w *WorkPick) { w.Mode, w.Path, w.Created = "existing_worktree", wt.Path, wt.CreatedAt.UnixNano() })
			})
		}
		if cloud || p.WorktreeMode == "worktree" {
			primary, worktree := thread.BaseBranchMenuGroups(st, proj, git.Branches, p.BaseBranch)
			branches := func(key, title string, names []string) {
				names = slices.DeleteFunc(names, func(b string) bool { return !found(b) })
				section(key, title, len(names), func(i int) {
					b := names[i]
					choice("work-branch-"+b, "arrow.triangle.pull", b, thread.BranchNote(proj, git.Branches, b), b == p.BaseBranch, func(w *WorkPick) { w.Branch = b })
				})
			}
			branches("work-branches", "Base branch", primary)
			branches("work-worktree-branches", "Worktree branches", worktree)
		}
		if !listed {
			Label(Body, "Nothing found", style.Color{}).Style(style.Padding(12, 4))
		}
	})
}
