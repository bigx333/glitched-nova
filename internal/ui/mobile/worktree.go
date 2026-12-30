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
	if s.DraftSettingsOf != "" {
		return p
	}
	return s.DraftWork.on(st, p)
}

// on adds the pick to p if it was made for the project of p.
func (pick WorkPick) on(st *state.AppState, p protocol.ThreadCreateParams) protocol.ThreadCreateParams {
	if p.ProjectID == "" || pick.ProjectID != p.ProjectID || !st.SameHost(pick.HostID, p.HostID) {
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
	s.newChatWork(st).change(st, s, edit)
}

// workStart is something new whose worktree and branch can be picked.
type workStart struct {
	p    protocol.ThreadCreateParams // it would start with now
	proj *protocol.Project           // that it works in, or nil
	pick *WorkPick
	git  *gitLookup
	now  func(*state.AppState) protocol.ThreadCreateParams // p, once more
	edit func(st *state.AppState, edit func(*WorkPick))
}

func (s *Shell) newChatWork(st *state.AppState) workStart {
	p := s.newThreadParams(st)
	return workStart{p, s.draftProject(st, p), &s.DraftWork, &s.gitLookup, s.newThreadParams, s.pickWork}
}

// shownWork is what the sheet of the worktree and branch is about: the new
// Captain while its sheet is open, and else the new chat.
func (s *Shell) shownWork(st *state.AppState) workStart {
	if s.NewCaptainSheetOpen {
		return s.newCaptainWork(st)
	}
	return s.newChatWork(st)
}

func (w workStart) change(st *state.AppState, s *Shell, edit func(*WorkPick)) {
	if w.pick.ProjectID != w.p.ProjectID || !st.SameHost(w.pick.HostID, w.p.HostID) {
		*w.pick = WorkPick{HostID: w.p.HostID, ProjectID: w.p.ProjectID}
	}
	edit(w.pick)
	s.touch()
}

// worktreesFor are the existing worktrees that the new chat p can work in.
func worktreesFor(st *state.AppState, p protocol.ThreadCreateParams) []protocol.Worktree {
	return slices.DeleteFunc(st.WorktreesForProject(p.ProjectID), func(wt protocol.Worktree) bool { return !st.SameHost(wt.HostID, p.HostID) })
}

func (s *Shell) worktreeGone(st *state.AppState, p protocol.ThreadCreateParams) bool {
	return workStart{p: p, pick: &s.DraftWork}.gone(st)
}

// gone reports whether the worktree that was picked was archived or deleted
// since. Its folder may still be there, or another worktree in its place. The
// pick stays until the user opens the sheet, so that nothing starts elsewhere
// unseen.
func (w workStart) gone(st *state.AppState) bool {
	return w.p.WorktreeMode == "existing_worktree" && !slices.ContainsFunc(worktreesFor(st, w.p), func(wt protocol.Worktree) bool {
		return wt.Path == w.p.WorktreePath && (w.pick.Created == 0 || w.pick.Created == wt.CreatedAt.UnixNano())
	})
}

// draftProject is the project that the new chat works in, or nil.
func (s *Shell) draftProject(st *state.AppState, p protocol.ThreadCreateParams) *protocol.Project {
	if s.currentChatThreadID(st) != "" || p.ProjectID == "" {
		return nil
	}
	return projectOf(st, p)
}

func projectOf(st *state.AppState, p protocol.ThreadCreateParams) *protocol.Project {
	projects := st.ProjectsForHost(p.HostID)
	if i := slices.IndexFunc(projects, func(pr protocol.Project) bool { return pr.ID == p.ProjectID }); i >= 0 {
		return &projects[i]
	}
	return nil
}

// place says where in its project it works. The branch is only named when it was
// picked.
func (w workStart) place(st *state.AppState) string {
	p, from := w.p, ""
	if w.pick.on(st, protocol.ThreadCreateParams{HostID: p.HostID, ProjectID: p.ProjectID}).BaseBranch != "" {
		from = "from " + p.BaseBranch
	}
	switch {
	case st.IsCloudProviderHost(p.HostID):
		return strings.TrimSpace("New sandbox " + from)
	case p.WorktreeMode == "worktree":
		return strings.TrimSpace("New worktree " + from)
	case w.gone(st):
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
	workButton(func() string {
		_ = st.Track(state.DomainThreads, state.DomainData)
		_ = s.track()
		return s.newChatWork(st).place(st)
	}, func() { s.openWorkSheet(st) })
}

func (s *Shell) openWorkSheet(st *state.AppState) {
	w := s.shownWork(st)
	if w.gone(st) {
		w.edit(st, func(w *WorkPick) { w.Mode, w.Path, w.Created = "", "", 0 })
	}
	w.git.ask(st, s, folderOf(st, w.p.HostID, w.p.ProjectID), w.now) // there may be new branches
	s.workSearch.Set("")
	s.workSheet.Set(true)
}

func workButton(place func() string, open func()) {
	btn := ui.Row().Key("mobile-work-btn").
		Style(style.Width(HitMin), style.Height(HitMin), style.Align(style.Center), style.Justify(style.Center), style.Radius(RadiusControl), style.NoShrink(true)).
		Role(ui.RoleButton).
		Label(func() string { return "Worktree and branch " + place() }).
		OnClick(func() {
			mygo.Haptics.Selection()
			open()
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
	shown := func() workStart {
		_ = st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
		_ = s.track()
		return s.shownWork(st)
	}
	ui.Watch(func() bool {
		return s.workSheet.Get() && shown().proj == nil // another chat was opened
	}, func(gone, _ bool) {
		if gone {
			s.workSheet.Set(false)
		}
	})
	Sheet(s, s.workSheet, SheetSpec{Detents: []float32{0.78}, Title: "Worktree and branch"}, func() {
		workSheetBody(s.workSearch, func() int {
			w := shown()
			if w.proj == nil {
				return 0
			}
			primary, worktree := thread.BaseBranchMenuGroups(st, w.proj, w.git.of(st, w.p).Branches, w.p.BaseBranch)
			return len(worktreesFor(st, w.p)) + len(primary) + len(worktree)
		}, func(l *workList) {
			if w := shown(); w.proj != nil {
				renderWorkChoices(st, w, l)
			}
		})
	})
}

// workSheetBody lists the choices, with a search field if there are many.
func workSheetBody(search *ui.Signal[string], count func() int, choices func(l *workList)) {
	ui.Column().Style(style.Width(style.Fill), style.Grow(1), style.Basis(0), style.Gap(12)).Children(func() {
		ui.Show(func() bool { return count() > 8 }, func() {
			sheetInset().Children(func() {
				searchField("mobile-work-search", search, "Search worktrees and branches…", "Search worktrees and branches")
			})
		})
		ui.ScrollView().Key("mobile-work-scroll").Style(style.Width(style.Fill), style.Grow(1), style.Basis(0)).Children(func() {
			sheetInset().Style(style.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
				ui.Dynamic(func() {
					l := &workList{query: strings.ToLower(strings.TrimSpace(search.Get()))}
					ui.Column().Style(style.Width(style.Fill), style.Gap(20)).Children(func() {
						choices(l)
						if !l.listed {
							Label(Body, "Nothing found", style.Color{}).Style(style.Padding(12, 4))
						}
					})
				})
			})
		})
	})
}

// workList is what the sheet lists for a search.
type workList struct {
	query  string
	listed bool // whether there was anything
}

func (l *workList) found(texts ...string) bool {
	return strings.Contains(strings.ToLower(strings.Join(texts, "\n")), l.query)
}

func (l *workList) section(key, title string, count int, row func(i int)) {
	if count == 0 {
		return
	}
	l.listed = true
	groupSection(key, title, "", func() {
		for i := range min(count, workRowsShown) {
			row(i)
		}
		if more := count - workRowsShown; more > 0 {
			GroupRow(key+"-more", GroupRowSpec{Title: strconv.Itoa(more) + " more", Subtitle: "Search to find them", Static: true})
		}
	})
}

func workChoice(key, icon, title, subtitle string, checked bool, pick func()) {
	label := title
	if subtitle != "" {
		label += ", " + subtitle
	}
	if checked {
		label += ", selected"
	}
	GroupRow(key, GroupRowSpec{Leading: func() { IconTile(icon, nil) }, Title: title, Wrap: true, Subtitle: subtitle, Checked: checked, AccessLabel: label}).OnClick(func() {
		mygo.Haptics.Selection()
		pick()
	})
}

// folders lists the ways to work in a project: in a new worktree unless that is
// left out, in the checkout and in the worktrees wts.
func (l *workList) folders(newWorktree bool, wts []protocol.Worktree, mode, path string, pick func(mode string, wt protocol.Worktree)) {
	modes := []struct{ mode, icon, title, note string }{
		{"worktree", "arrow.triangle.branch", "New worktree", "Isolated git worktree on a new branch"},
		{"checkout", "folder", "Current checkout", "Edit directly in the project's active working tree"},
	}
	if !newWorktree {
		modes = modes[1:]
	}
	if l.query == "" {
		l.section("work-modes", "Work in", len(modes), func(i int) {
			m := modes[i]
			workChoice("work-"+m.mode, m.icon, m.title, m.note, mode == m.mode, func() { pick(m.mode, protocol.Worktree{}) })
		})
	}
	wts = slices.DeleteFunc(wts, func(wt protocol.Worktree) bool { return !l.found(thread.WorktreeShortName(wt), wt.Branch, wt.Path) })
	l.section("work-worktrees", "Existing worktrees", len(wts), func(i int) {
		wt := wts[i]
		note := wt.Path
		if wt.Branch != "" {
			note = wt.Branch + "\n" + note
		}
		if wt.Dirty {
			note = "Uncommitted changes · " + note
		}
		workChoice("work-wt-"+cmp.Or(wt.ID, wt.Path), "folder", thread.WorktreeShortName(wt), note, path != "" && path == wt.Path, func() { pick("existing_worktree", wt) })
	})
}

func (l *workList) branches(key, title string, names []string, note func(branch string) string, current string, pick func(branch string)) {
	names = slices.DeleteFunc(names, func(b string) bool { return !l.found(b) })
	l.section(key, title, len(names), func(i int) {
		b := names[i]
		workChoice("work-branch-"+b, "arrow.triangle.pull", b, note(b), b == current, func() { pick(b) })
	})
}

func renderWorkChoices(st *state.AppState, start workStart, l *workList) {
	p, proj := start.p, start.proj
	git, cloud := start.git.of(st, p), st.IsCloudProviderHost(p.HostID)
	if !cloud {
		path := ""
		if p.WorktreeMode == "existing_worktree" {
			path = p.WorktreePath
		}
		l.folders(!git.OneFolder, worktreesFor(st, p), p.WorktreeMode, path, func(mode string, wt protocol.Worktree) {
			start.edit(st, func(w *WorkPick) {
				w.Mode, w.Path, w.Created = mode, wt.Path, 0
				if wt.Path != "" {
					w.Created = wt.CreatedAt.UnixNano()
				}
			})
		})
	}
	if cloud || p.WorktreeMode == "worktree" {
		primary, worktree := thread.BaseBranchMenuGroups(st, proj, git.Branches, p.BaseBranch)
		note := func(b string) string { return thread.BranchNote(proj, git.Branches, b) }
		pick := func(b string) { start.edit(st, func(w *WorkPick) { w.Branch = b }) }
		l.branches("work-branches", "Base branch", primary, note, p.BaseBranch, pick)
		l.branches("work-worktree-branches", "Worktree branches", worktree, note, p.BaseBranch, pick)
	}
}
