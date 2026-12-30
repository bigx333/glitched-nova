package mobile

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/thread"
)

// threadWorkUI is the sheet that switches the branch and the worktree of a
// thread. Unlike the one of a new chat, it does what is tapped at once.
type threadWorkUI struct {
	sheet  *ui.Signal[bool]
	search *ui.Signal[string]
	git    *ui.Signal[*threadGit] // replaced, never changed
	thread string                 // that it was opened for
	asked  int                    // counts the questions to Git; the last one counts
}

// threadGit is what Git says of the folder of a thread.
type threadGit struct {
	folder projectFolder
	asking bool
	fresh  bool // the last question got this answer
	thread.ProjectGit
}

func newThreadWorkUI() *threadWorkUI {
	return &threadWorkUI{sheet: ui.NewSignal(false), search: ui.NewSignal(""), git: ui.NewSignal(&threadGit{})}
}

// threadWork is where a thread works.
type threadWork struct {
	th     protocol.Thread
	folder projectFolder
	proj   *protocol.Project // nil if there is none, or the thread stays where it is
	asleep bool              // its machine, so that Git isn't asked
}

// threadWorkOf returns ok if the thread has a branch or a worktree to switch.
func threadWorkOf(st *state.AppState, threadID string) (w threadWork, ok bool) {
	th, ok := chatThread(st, threadID)
	if !ok || th.Archived || st.PendingLaunch(threadID) != nil || state.IsPendingLaunchID(threadID) {
		return w, false
	}
	host, root := panes.ThreadFolder(st, threadID)
	if st.SameHost(host, "") {
		host = "" // which has several names
	}
	w = threadWork{th: *th, folder: projectFolder{st.ActiveHub.ID, host, root}, asleep: st.BoatHostStatus(host).DeferReads}
	if i := slices.IndexFunc(st.Projects, func(pr protocol.Project) bool { return pr.ID == th.ProjectID }); i >= 0 && !fixedPlacement(st, threadID) {
		w.proj = &st.Projects[i]
	}
	return w, root != "" && (th.ProjectID != "" || th.Branch != "")
}

// place names the folder and the branch.
func (w threadWork) place() string {
	at := "Current checkout"
	if w.th.WorktreeMode == "worktree" || w.th.WorktreeMode == "existing_worktree" {
		at = thread.WorktreeShortName(protocol.Worktree{Path: w.folder.root})
	}
	if w.th.ProjectID == "" {
		at = ""
	}
	return strings.Trim(at+" · "+w.th.Branch, " ·")
}

func (u *threadWorkUI) ask(st *state.AppState, folder projectFolder) {
	git := *u.git.Peek()
	if git.folder != folder {
		git = threadGit{folder: folder}
	}
	git.asking, git.fresh = true, false
	u.git.Set(&git)
	u.asked++
	question := u.asked
	var answer thread.ProjectGit
	runOnHubWithTimeout(st, 5*time.Second, func(ctx context.Context, hub state.Backend) error {
		answer = thread.LookUpProjectGit(ctx, hub, folder.host, folder.root)
		return nil
	}, func(error) {
		if question != u.asked {
			return
		}
		git := *u.git.Peek()
		git.asking = false
		git.fresh = answer.Known
		if answer.Known || answer.OneFolder || !git.Known {
			git.ProjectGit = answer // Otherwise the last one is better than nothing.
		}
		u.git.Set(&git)
	})
}

// renderThreadWorkButton opens the sheet for the chat's thread.
func renderThreadWorkButton(st *state.AppState, s *Shell, threadID string) {
	workButton(func() string { return threadWorkPlace(st, threadID) }, func() {
		u := perHub(s, newThreadWorkUI)
		u.thread = threadID
		u.search.Set("")
		u.sheet.Set(true)
	})
}

func threadWorkPlace(st *state.AppState, threadID string) string {
	_ = st.Track(state.DomainThreads, state.DomainData)
	w, ok := threadWorkOf(st, threadID)
	if !ok {
		return ""
	}
	return w.place()
}

func renderThreadWorkSheet(st *state.AppState, s *Shell) {
	u := perHub(s, newThreadWorkUI)
	shown := func() (threadWork, bool) {
		_ = st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
		_ = s.track()
		if s.currentChatThreadID(st) != u.thread {
			return threadWork{}, false
		}
		return threadWorkOf(st, u.thread)
	}
	// It closes when another chat opens or the thread goes. Git is asked when it
	// opens, and again when the thread moves or switches, or its machine wakes.
	type at struct {
		open, gone, asleep bool
		folder             projectFolder
		branch             string
	}
	ui.Watch(func() at {
		if !u.sheet.Get() {
			return at{}
		}
		w, ok := shown()
		return at{true, !ok, w.asleep, w.folder, w.th.Branch}
	}, func(now, _ at) {
		switch {
		case now.gone:
			u.sheet.Set(false)
		case now.open && !now.asleep:
			u.ask(st, now.folder)
		}
	})
	Sheet(s, u.sheet, SheetSpec{Detents: []float32{0.78}, Title: "Worktree and branch"}, func() {
		git := func(w threadWork) threadGit {
			if g := u.git.Get(); g.folder == w.folder {
				return *g
			}
			return threadGit{}
		}
		worktrees := func(w threadWork) []protocol.Worktree {
			if w.proj == nil {
				return nil
			}
			return worktreesFor(st, protocol.ThreadCreateParams{HostID: w.folder.host, ProjectID: w.proj.ID})
		}
		workSheetBody(u.search, func() int {
			w, ok := shown()
			if !ok {
				return 0
			}
			return len(worktrees(w)) + len(thread.BranchChoices(w.th.Branch, git(w).Branches))
		}, func(l *workList) {
			if w, ok := shown(); ok {
				renderThreadWorkChoices(st, u, w, git(w), worktrees(w), l)
			}
		})
	})
}

func renderThreadWorkChoices(st *state.AppState, u *threadWorkUI, w threadWork, git threadGit, wts []protocol.Worktree, l *workList) {
	// act does what was tapped, for the thread as it is then.
	act := func(do func(run state.RunCall)) {
		u.sheet.Set(false)
		do(phoneRunCall(st))
	}
	current := cmp.Or(w.th.Branch, git.Branches.Current)
	if git.fresh {
		current = cmp.Or(git.Branches.Current, current) // The roster of a Captain may lag behind.
	}
	branches := thread.BranchChoices(current, git.Branches)
	note := func(b string) string {
		if w.proj != nil && b == w.proj.DefaultBranch {
			return "default"
		}
		return ""
	}
	l.branches("work-branches", "Branch", branches, note, current, func(b string) {
		act(func(run state.RunCall) { st.SwitchBranch(run, w.th.ID, w.folder.root, b) })
	})
	if why := missingBranches(w, git); why != "" && l.query == "" {
		l.listed = true
		Label(Meta, why, style.Color{}).Style(style.Padding(0, 4))
	}
	if w.proj == nil {
		return
	}
	mode, path := w.th.WorktreeMode, ""
	if mode == "worktree" || mode == "existing_worktree" {
		path = w.folder.root
	}
	// The hub gives a thread one worktree of its own.
	l.folders(mode != "worktree" && !git.OneFolder, wts, mode, path, func(to string, wt protocol.Worktree) {
		act(func(run state.RunCall) {
			if to == mode && wt.Path == "" || wt.Path != "" && wt.Path == path {
				return // It works there already.
			}
			base := w.proj.DefaultBranch
			if wt.Path != "" {
				base = wt.Branch
			}
			st.MoveThreadToProject(run, w.th.ID, w.proj.ID, to, wt.Path, base, nil)
		})
	})
}

// missingBranches says why the sheet doesn't list all branches of the folder.
func missingBranches(w threadWork, git threadGit) string {
	switch {
	case git.Known && !git.OneFolder:
		return ""
	case w.asleep:
		return "The machine is asleep, so its branches can't be listed."
	case git.asking:
		return "Loading branches…"
	case git.OneFolder:
		return "The folder has no Git repository, or one without a commit."
	}
	return "The branches couldn't be loaded."
}
