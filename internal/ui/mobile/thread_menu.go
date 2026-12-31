package mobile

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// threadMenu is the sheet with what can be done to a thread. Holding its row
// in a list opens it, or the button in the top bar of its chat.
type threadMenu struct {
	open *ui.Signal[bool]
	page *ui.Signal[*threadMenuPage]
}

// threadMenuPage is the menu, or one that an entry of it opened. Its entries
// stay as they are while it shows, so that none moves under the finger. What
// a tap does goes by the thread as it is then (threadMenuEntry).
type threadMenuPage struct {
	thread string          // its ID
	path   []threadMenuRow // the entries that led here
	title  string
	rows   []threadMenuRow
	back   *threadMenuPage
	rename *protocol.Thread // shows the field for its name instead of rows
}

type threadMenuRow struct {
	key, title, subtitle string

	icon    string  // of theme.Icon, or
	svg     *ui.SVG // a drawing
	checked bool
	do      func()                 // closes the menu first
	more    func() *threadMenuPage // or shows another page
}

func phoneRunCall(st *state.AppState) state.RunCall {
	return func(timeout time.Duration, work func(ctx context.Context) error, done func(err error)) {
		runBackendWithTimeout(st, timeout, work, done)
	}
}

// runOnHub is runBackend for what is asked of the hub on screen: once there is
// another, the calls fail and onDone isn't called.
func runOnHub(st *state.AppState, call func(ctx context.Context, hub state.Backend) error, onDone func(err error)) {
	runOnHubWithTimeout(st, 15*time.Second, call, onDone)
}

func runOnHubWithTimeout(st *state.AppState, timeout time.Duration, call func(ctx context.Context, hub state.Backend) error, onDone func(err error)) {
	hub, run := st.OnHub(phoneRunCall(st))
	run(timeout, func(ctx context.Context) error { return call(ctx, hub) }, onDone)
}

// threadMenuEntry returns the entry of a thread's menu that path leads to, as
// it would be now. If there is none any more, the user learns that nothing was
// done.
func (s *Shell) threadMenuEntry(st *state.AppState, threadID string, path ...threadMenuRow) (threadMenuRow, bool) {
	var rows []threadMenuRow
	if th, ok := chatThread(st, threadID); ok && !th.Archived {
		rows = threadMenuRows(st, s, *th)
	}
	for i, was := range path {
		at := slices.IndexFunc(rows, func(r threadMenuRow) bool { return r.key == was.key && r.title == was.title })
		if at < 0 {
			break
		}
		if i == len(path)-1 {
			return rows[at], true
		}
		rows = rows[at].more().rows
	}
	st.PushToast(state.ToastInfo, "The thread has changed", "Nothing was done.")
	return threadMenuRow{}, false
}

func (s *Shell) openThreadMenu(st *state.AppState, threadID string) {
	th, ok := chatThread(st, threadID)
	if !ok || th.Archived {
		return
	}
	s.threadMenu.page.Set(&threadMenuPage{thread: threadID, title: threadDisplayTitle(*th), rows: threadMenuRows(st, s, *th)})
	s.threadMenu.open.Set(true)
}

// followThreadMenu does what the entry of a thread's menu does that keys lead
// to, or opens the menu at its choices.
func (s *Shell) followThreadMenu(st *state.AppState, threadID string, keys ...string) {
	var rows, path []threadMenuRow
	if th, ok := chatThread(st, threadID); ok && !th.Archived {
		rows = threadMenuRows(st, s, *th)
	}
	for i, key := range keys {
		at := slices.IndexFunc(rows, func(r threadMenuRow) bool { return r.key == key })
		if at < 0 {
			st.PushToast(state.ToastInfo, "The thread has changed", "Nothing was done.")
			return
		}
		row := rows[at]
		if path = append(path, row); row.more == nil {
			row.do()
			return
		}
		pg := row.more()
		if rows = pg.rows; i == len(keys)-1 {
			pg.thread, pg.path = threadID, path
			s.threadMenu.page.Set(pg)
			s.threadMenu.open.Set(true)
		}
	}
}

// renderThreadMenuButton shows the menu's button for the chat on screen.
func renderThreadMenuButton(st *state.AppState, s *Shell) {
	current := func() string {
		_ = s.track()
		_ = st.Track(state.DomainThreads)
		_ = s.activeTabSig.Get()
		if th, ok := chatThread(st, s.currentChatThreadID(st)); ok && !th.Archived {
			return th.ID
		}
		return ""
	}
	ui.Show(func() bool { return current() != "" }, func() {
		navIconButton("mobile-thread-menu", "Thread menu", func() {
			theme.Icon("ellipsis", IconNav, style.Palette.Text)
		}).OnClick(func() {
			mygo.Haptics.Selection()
			s.openThreadMenu(st, ui.Untrack(current))
		})
	})
}

// threadMenuRows are the entries for th, named as in the desktop's menu.
func threadMenuRows(st *state.AppState, s *Shell, th protocol.Thread) []threadMenuRow {
	id, run := th.ID, phoneRunCall(st)
	captain := th.Kind == protocol.ThreadKindCaptain
	// gone leaves the chat of a thread that went away.
	gone := func() { s.leaveThread(st, id, captain) }
	pl := st.PendingLaunch(id)
	var rows []threadMenuRow
	if pl != nil || state.IsPendingLaunchID(id) {
		if pl != nil && pl.Failed && pl.RetryFn != nil {
			rows = append(rows, threadMenuRow{key: "launch", title: "Retry", svg: theme.GlitchedSVG("undo"), do: pl.RetryFn})
		}
		return append(rows, threadMenuRow{key: "dismiss", title: "Delete", icon: "xmark", do: func() {
			s.dismissLaunch(st, id, captain)
		}})
	}

	if st.CanStop(id) {
		rows = append(rows, threadMenuRow{key: "stop", title: "Stop run", icon: "stop.fill", do: func() { st.StopThread(run, id) }})
	}
	if captain && th.Status == protocol.ThreadStatusError {
		rows = append(rows, threadMenuRow{key: "retry", title: "Retry", svg: theme.GlitchedSVG("undo"), do: func() { st.RetryCaptain(run, th) }})
	}
	if row, ok := s.contentsRow(st, th); ok {
		rows = append(rows, row)
	}
	if row, ok := s.findRow(st, th); ok {
		rows = append(rows, row)
	}
	if _, root := panes.ThreadFolder(st, id); root != "" {
		rows = append(rows, threadMenuRow{key: "diffs", title: "Diffs", icon: "doc.on.doc", do: func() { s.openPage(diffsPage, id) }})
		rows = append(rows, threadMenuRow{key: "files", title: "Files", icon: "folder", do: func() { s.openFiles(id) }})
		if projectOfThread(st, id) >= 0 {
			rows = append(rows, threadMenuRow{key: "setup", title: "Setup", icon: "wrench.and.screwdriver", do: func() { s.openPage(setupPage, id) }})
		}
	}
	if undo := st.RollbackUndo(id); undo != nil {
		rows = append(rows, threadMenuRow{key: "undo-rollback", title: "Undo rollback", icon: "arrow.uturn.forward", do: func() {
			st.UndoRollback(id, undo.ID, s.history(st, id).Reload)
		}})
	}
	if captain {
		rows = append(rows, threadMenuRow{key: "issues", title: "Issues", icon: "circle.inset.filled", do: func() { s.openPage(captainIssuesPage, id) }})
	}
	rows = append(rows, threadMenuRow{key: "crew", title: crewPageTitle(st, id), icon: "person.2", do: func() { s.openPage(crewPage, id) }})
	rows = append(rows, threadMenuRow{key: "artifacts", title: "Artifacts", icon: "photo", do: func() { s.openPage(artifactsPage, id) }})
	rows = append(rows, threadMenuRow{key: "shells", title: "Shells", icon: "terminal", do: func() { s.openPage(shellsPage, threadShells+id) }})
	rows = append(rows, threadMenuRow{key: "preview", title: "Preview", icon: "globe", do: func() { s.openPage(previewPage, id) }})
	rows = append(rows, threadMenuRow{key: "todos", title: "To-dos", icon: "checklist", do: func() { s.openTodos(st, id) }})
	rows = append(rows, threadMenuRow{key: "linked", title: "Pull requests & issues", icon: "arrow.triangle.pull", do: func() { s.openPage(linkedPage, id) }})
	rows = append(rows, threadMenuRow{key: "rename", title: "Rename…", icon: "square.and.pencil", more: func() *threadMenuPage {
		return &threadMenuPage{title: "Rename", rename: &th}
	}})
	if !captain {
		pin := "Pin Thread"
		if th.Pinned {
			pin = "Unpin Thread"
		}
		rows = append(rows, threadMenuRow{key: "pin", title: pin, icon: "pin", do: func() { st.PinThread(run, id, !th.Pinned) }})
	}
	rows = append(rows, threadMenuRow{key: "copy", title: "Copy link", icon: "doc.on.doc", do: func() { st.CopyThreadLink(s.clipboard, id) }})
	if !captain {
		rows = append(rows, threadMenuRow{key: "snooze", title: "Snooze", svg: theme.GlitchedSVG("clock"), do: func() {
			s.SnoozeTargetThreadID = id
			s.SnoozeSheetOpen = true
			s.snoozeSheetSig.Set(true)
			s.touch()
		}})
		if state.Snoozed(th, time.Now()) || th.Disposition == protocol.DispositionSettled || th.Settled {
			rows = append(rows, threadMenuRow{key: "reopen", title: "Back to inbox", svg: theme.GlitchedSVG("undo"), do: func() { reopenMobileThread(st, id) }})
		} else {
			rows = append(rows, threadMenuRow{key: "settle", title: "Mark settled", svg: theme.GlitchedSVG("check-circle"), do: func() { settleMobileThread(st, id) }})
		}
	}
	if !captain || len(st.Projects) > 0 || st.UnansweredNames() != "" {
		rows = append(rows, threadMenuRow{key: "project", title: "Move to Project", icon: "folder", more: func() *threadMenuPage { return moveToProjectPage(st, th) }})
	}
	if len(st.Folders) > 0 {
		rows = append(rows, threadMenuRow{key: "folder", title: "Move to Folder", icon: "folder", more: func() *threadMenuPage { return moveToFolderPage(st, th) }})
	}
	if group, ok := groupToOrder(st, th); ok {
		rows = append(rows, threadMenuRow{key: "order", title: "Change order", icon: "equal", do: func() {
			o := perHub(s, newOrderUI)
			o.group.Set(group)
			o.open.Set(true)
		}})
	}
	if st.CanMakeCaptain(th) {
		rows = append(rows, threadMenuRow{key: "make-captain", title: "Make Captain", icon: "sparkles", do: func() { st.ConfirmMakeCaptain(run, id) }})
	}
	if targets := st.MoveTargetHosts(th); !captain && len(targets) > 0 {
		rows = append(rows, threadMenuRow{key: "host", title: "Move to Machine / Sandbox", icon: "server.rack", more: func() *threadMenuPage {
			pg := &threadMenuPage{title: "Move to Machine / Sandbox"}
			for _, h := range targets {
				name, subtitle := st.MoveTargetLabel(h)
				pg.rows = append(pg.rows, threadMenuRow{key: "host-" + h.ID, title: name, subtitle: subtitle, icon: "server.rack", do: func() {
					st.MoveThreadToHost(run, id, h.ID, func(moved string) { s.openThread(st, moved) }, s.stays(st))
				}})
			}
			return pg
		}})
	}
	if captain {
		rows = append(rows, threadMenuRow{key: "demote", title: "Demote to Thread", icon: "chevron.down", do: func() { st.DemoteCaptain(run, id) }})
	}
	rows = append(rows, threadMenuRow{key: "archive", title: "Archive", svg: archiveSVG, do: func() {
		archiveThread(st, id)
		gone()
	}})
	if captain {
		rows = append(rows, threadMenuRow{key: "delete", title: "Delete", icon: "xmark", do: func() {
			st.ConfirmDeleteCaptain(run, id, threadDisplayTitle(th), gone)
		}})
	}
	return rows
}

// stays returns whether the user is where they are now by then, and does
// nothing there that another chat would interrupt.
func (s *Shell) stays(st *state.AppState) func() bool {
	type screen struct {
		tab  int
		chat string
		busy bool
	}
	here := func() screen {
		chat := s.currentChatThreadID(st)
		writing := chat != "" && (strings.TrimSpace(s.DraftText) != "" || len(s.shownFiles()) > 0)
		return screen{s.ActiveTab, chat, writing || s.ComposingNew || s.anySheetOpen() || st.Modal != nil}
	}
	// The menu that asks is still on its way out.
	was := here()
	was.busy = false
	return func() bool { return here() == was }
}

func moveToProjectPage(st *state.AppState, th protocol.Thread) *threadMenuPage {
	run := phoneRunCall(st)
	pg := &threadMenuPage{title: "Move to Project"}
	for _, pr := range st.Projects {
		in := th.ProjectID == pr.ID
		pg.rows = append(pg.rows, threadMenuRow{key: "project-" + pr.ID, title: pr.Name, subtitle: st.ProjectPlace(pr), icon: "folder", checked: in, more: func() *threadMenuPage {
			mode := func(key, title string) threadMenuRow {
				return threadMenuRow{key: "mode-" + key, title: title, icon: "folder", checked: in && th.WorktreeMode == key, do: func() {
					st.MoveThreadToProject(run, th.ID, pr.ID, key, "", pr.DefaultBranch, nil)
				}}
			}
			rows := []threadMenuRow{mode("worktree", "New worktree"), mode("checkout", "Current checkout")}
			host, _ := panes.ThreadFolder(st, th.ID)
			for _, wt := range worktreesFor(st, protocol.ThreadCreateParams{HostID: host, ProjectID: pr.ID}) {
				rows = append(rows, threadMenuRow{key: "wt-" + cmp.Or(wt.ID, wt.Path), title: thread.WorktreeShortName(wt), subtitle: cmp.Or(wt.Branch, wt.Path), icon: "arrow.triangle.branch", checked: th.WorktreePath == wt.Path, do: func() {
					st.MoveThreadToProject(run, th.ID, pr.ID, "existing_worktree", wt.Path, wt.Branch, nil)
				}})
			}
			return &threadMenuPage{title: pr.Name, rows: rows}
		}})
	}
	if names := st.UnansweredNames(); names != "" && len(st.Projects) == 0 {
		pg.rows = append(pg.rows, threadMenuRow{key: "unanswered", title: names + " didn't answer", subtitle: "Projects there don't show. Try again", icon: "arrow.clockwise", do: func() { st.ReadProjects(run) }})
	}
	if th.Kind == protocol.ThreadKindCaptain {
		return pg // a Captain needs a project, as on the desktop
	}
	pg.rows = append(pg.rows, threadMenuRow{key: "scratch", title: "Scratch (no project)", icon: "folder", checked: th.ProjectID == "", do: func() {
		st.MoveThreadToProject(run, th.ID, "", "scratch", "", "", nil)
	}})
	return pg
}

func moveToFolderPage(st *state.AppState, th protocol.Thread) *threadMenuPage {
	pg := &threadMenuPage{title: "Move to Folder"}
	row := func(id, name string) {
		pg.rows = append(pg.rows, threadMenuRow{key: "folder-" + id, title: name, icon: "folder", checked: th.FolderID == id, do: func() {
			st.MoveThreadToFolder(phoneRunCall(st), th.ID, id)
		}})
	}
	for _, f := range st.Folders {
		row(f.ID, f.Name)
	}
	row("", "Unfiled")
	return pg
}

func renderThreadMenu(st *state.AppState, s *Shell) {
	c := ui.Current()
	safe, window := c.SafeArea(), c.Size()
	m := s.threadMenu
	s.clipboard = func(text string) { c.Clipboard().SetText(text) }
	Sheet(s, m.open, SheetSpec{
		DetentsFunc: func() []float32 {
			height := 20 + HitMin + 16 + sheetScrollBottom
			if pg := m.page.Get(); pg != nil {
				if pg.rename != nil {
					height += 90
				}
				for _, r := range pg.rows {
					if height += RowHeight; r.subtitle != "" {
						height += RowHeightTwoLine - RowHeight
					}
				}
			}
			return []float32{min((height+safe.Get().Bottom)/max(window.Get().Height, 1), 0.9)}
		},
		Label: "Thread menu",
	}, func() {
		ui.DynamicOn(m.page.Get, func(pg *threadMenuPage) {
			switch {
			case pg == nil:
			case pg.rename != nil:
				renderThreadRename(st, s, pg)
			default:
				renderThreadMenuPage(st, s, pg)
			}
		})
	})
}

func renderThreadMenuPage(st *state.AppState, s *Shell, pg *threadMenuPage) {
	m := s.threadMenu
	ui.Row().Style(style.Width(style.Fill), style.MinHeight(HitMin), style.Padding(0, ScreenMargin, 8, ScreenMargin), style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		if pg.back != nil {
			navIconButton("mobile-menu-back", "Back to the menu", func() {
				theme.Icon("chevron.left", IconNav, style.Palette.Text)
			}).OnClick(func() { m.page.Set(pg.back) })
		}
		Label(SheetTitle, pg.title, style.Color{}).Style(style.Grow(1), style.Basis(0), style.MaxLines(2)).Role(ui.RoleHeading).Level(1)
	})
	ui.ScrollView().Key("mobile-thread-menu-scroll").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
		sheetInset().Style(style.Padding(0, ScreenMargin, sheetScrollBottom, ScreenMargin)).Children(func() {
			Group(func() {
				for _, r := range pg.rows {
					GroupRow("mobile-menu-"+r.key, GroupRowSpec{
						Leading: func() { IconTile(r.icon, r.svg) }, Title: r.title, Wrap: true, Subtitle: r.subtitle, Checked: r.checked, Chevron: r.more != nil,
					}).OnClick(func() {
						mygo.Haptics.Selection()
						path := append(slices.Clone(pg.path), r)
						now, ok := s.threadMenuEntry(st, pg.thread, path...)
						if !ok {
							m.open.Set(false)
							return
						}
						if now.more != nil {
							next := now.more()
							next.back, next.thread, next.path = pg, pg.thread, path
							m.page.Set(next)
							return
						}
						m.open.Set(false)
						now.do()
					})
				}
			})
		})
	})
}

func renderThreadRename(st *state.AppState, s *Shell, pg *threadMenuPage) {
	m, th := s.threadMenu, *pg.rename
	title := ui.NewSignal(th.Title)
	save := func() {
		if strings.TrimSpace(title.Peek()) == "" {
			return
		}
		m.open.Set(false)
		if title.Peek() == th.Title {
			return
		}
		if _, ok := s.threadMenuEntry(st, pg.thread, pg.path...); ok {
			st.RenameThread(th.ID, title.Peek())
		}
	}
	// The buttons are up here, so that the keyboard leaves room for the text.
	ui.Row().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 8, ScreenMargin), style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		Label(SheetTitle, "Rename", style.Color{}).Style(style.Grow(1), style.Basis(0), style.SingleLine(true)).Role(ui.RoleHeading).Level(1)
		Button("mobile-rename-cancel", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Cancel"}).OnClick(func() { m.open.Set(false) })
		ui.DynamicOn(func() bool { return strings.TrimSpace(title.Get()) == "" }, func(empty bool) {
			Button("mobile-rename-save", ButtonSpec{Variant: ButtonPrimary, Compact: true, Label: "Save", AccessLabel: "Save name", Disabled: empty}).OnClick(save)
		})
	})
	sheetInset().Children(func() {
		in := Field("mobile-rename-in", title, FieldSpec{Label: "Name"}).
			MaxLength(state.MaxThreadTitleLen).ReturnKey(ui.ReturnDone).OnSubmit(save)
		in.AutoFocus()
	})
}
