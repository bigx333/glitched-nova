package mobile

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/pulls"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// What the desktop shows as tabs of a pull request are screens of their own
// here. The page's item names them: a pull request's id, then "?" and one of
// these. A file's path follows pullFile.
const (
	pullGuide = "guide"
	pullFiles = "files"
	pullFile  = "file="
	pullNew   = "new" // of no pull request
)

func pullPlace(id, part string) string { return id + "?" + part }

func pullPlaceTitle(part string) string {
	switch {
	case part == pullGuide:
		return "Guide"
	case part == pullNew:
		return "New pull request"
	case strings.HasPrefix(part, pullFile):
		return path.Base(strings.TrimPrefix(part, pullFile))
	}
	return "Changed files"
}

func renderPullPlace(st *state.AppState, s *Shell, ps *pullsUI, id, part string) {
	switch {
	case part == pullGuide:
		renderPullGuide(st, s, id)
	case part == pullNew:
		renderNewPull(st, s, ps)
	case strings.HasPrefix(part, pullFile):
		renderPullFile(st, ps, id, strings.TrimPrefix(part, pullFile))
	default:
		renderPullFiles(st, s, ps, id)
	}
}

// renderPullPlaces are the rows of a pull request that lead to them.
func renderPullPlaces(s *Shell, ps *pullsUI, pr *protocol.PullRequest) {
	Group(func() {
		row := func(key, title, value string, open func()) {
			GroupRow("pull-"+key, GroupRowSpec{Title: title, Value: value, Chevron: true}).OnClick(func() {
				mygo.Haptics.Selection()
				open()
			})
		}
		files := ""
		if pr.ChangedFiles > 0 {
			files = fmt.Sprint(pr.ChangedFiles)
		}
		row("files", "Changed files", files, func() { s.openPage(pullsPage, pullPlace(pr.ID, pullFiles)) })
		row("guide", "Guide", "", func() { s.openPage(pullsPage, pullPlace(pr.ID, pullGuide)) })
		starting := ""
		if ps.StartingThread(pr.ID)() {
			starting = "Starting…"
		}
		row("chat", "Chat with Nova", starting, func() { ps.chat.Set(starting == "") })
	})
}

func renderPullGuide(st *state.AppState, s *Shell, id string) {
	s.ensureMarkdownLinks(st)
	s.bindMarkdownTheme(st)
	ui.ScrollView().Key("mobile-pull-guide").TrackScroll(s.screenScroll(st)).
		Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(16, ScreenMargin, 24, ScreenMargin)).Children(func() {
			ui.Dynamic(func() {
				_ = st.Track(state.DomainData)
				if pr := pulls.Find(st, id); pr != nil {
					s.markdownView(func(o *markdown.Options) {
						markdown.View(pulls.Guide(pr), o).Key("mobile-pull-guide-md").Style(style.Width(style.Fill))
					})
					return
				}
				renderPullMissing(st)
			})
		})
	})
}

// withPullDiff builds what shows the changed files, or says why there are
// none. It asks for them once the pull request is known.
func withPullDiff(st *state.AppState, ps *pullsUI, id string, content func(refresh func())) {
	c := ui.Current()
	fetch := func(again bool) {
		if pr := pulls.Find(st, id); pr != nil {
			ps.FetchDiff(st, *pr, again)
		}
	}
	ui.Effect(func() {
		_ = st.Track(state.DomainData, state.DomainConnection)
		if !issuesOffline(st) && !ps.DiffFetched[id] && !ps.DiffLoading[id] && pulls.Find(st, id) != nil {
			c.Post(func() { fetch(false) })
		}
	})
	ui.Show(func() bool {
		_, _ = ps.DiffRev.Get(), st.Track(state.DomainData)
		return len(ps.DiffFiles[id]) > 0 && pulls.Find(st, id) != nil
	}, func() {
		content(func() { fetch(true) })
	}, func() {
		ui.ScrollView().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Dynamic(func() {
				_, _ = ps.DiffRev.Get(), st.Track(state.DomainData, state.DomainConnection)
				again := func() {
					Button("mobile-pull-diff-again", ButtonSpec{Variant: ButtonSecondary, Icon: "arrow.clockwise", Label: "Refresh"}).OnClick(func() { fetch(true) })
				}
				switch why := ps.DiffError[id]; {
				case pulls.Find(st, id) == nil:
					renderPullMissing(st)
				case ps.DiffLoading[id]:
					phoneLoading("Loading the changes…")
				case issuesOffline(st):
					EmptyState(theme.EmptyStateSpec{Icon: "exclamationmark.triangle", Title: "Not connected to the hub", Body: "The changes appear once the app reaches the hub again."})
				case why != "":
					EmptyState(theme.EmptyStateSpec{Icon: "exclamationmark.triangle", Title: "Couldn't load the changes", Body: why, Action: again})
				case !ps.DiffFetched[id]:
					phoneLoading("Loading the changes…")
				default:
					EmptyState(theme.EmptyStateSpec{Icon: "doc.text", Title: "No changed files", Body: "This pull request changes nothing.", Action: again})
				}
			})
		})
	})
}

func renderPullFiles(st *state.AppState, s *Shell, ps *pullsUI, id string) {
	withPullDiff(st, ps, id, func(refresh func()) {
		type fileRow struct {
			f           protocol.PullDiffFile
			first, last bool
		}
		rows := ui.NewMemoFunc(func() []fileRow {
			_ = ps.DiffRev.Get()
			files := ps.DiffFiles[id]
			out := make([]fileRow, len(files))
			for i, f := range files {
				// The row shows none of the text.
				f.OldContent, f.NewContent, f.Patch = "", "", ""
				out[i] = fileRow{f, i == 0, i == len(files)-1}
			}
			return out
		}, slices.Equal)
		loading := ui.NewSignal(false)
		ui.Watch(func() bool { _ = ps.DiffRev.Get(); return ps.DiffLoading[id] }, func(now, _ bool) { loading.Set(now) })
		ui.List(rows.Get, func(r fileRow) string { return r.f.Path }, func(r fileRow, _ ui.ListRow) {
			ui.Dynamic(func() { // of the colors
				view := func() { viewedButton(r.f, func() { ps.ToggleViewed(st, id, r.f.Path) }) }
				changedFileRow(r.f.Path, r.f.Additions, r.f.Deletions, "", r.first, r.last, view, func() {
					s.openPage(pullsPage, pullPlace(id, pullFile+r.f.Path))
				})
			})
		}).Key("mobile-pull-files").TrackScroll(s.screenScroll(st)).PullToRefresh(loading, refresh).
			Style(style.Width(style.Fill), style.Height(style.Fill), style.Padding(12, ScreenMargin, 24, ScreenMargin))
	})
}

// changedFileRow is a row of a card of changed files. lead, if any, builds
// what stands before its name, HitMin wide. note, if any, is under it.
func changedFileRow(name string, add, del int, note string, first, last bool, lead, open func()) {
	cardRow(ui.Column(), first, last).Children(func() {
		left := ScreenMargin
		if lead != nil {
			left = 4
		}
		if !first {
			inset := left
			if lead != nil {
				inset += HitMin
			}
			theme.Divider().Style(style.Margin(0, 0, 0, inset))
		}
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
			if lead != nil {
				lead()
			}
			dir, base := path.Split(name)
			row := ui.Row().
				Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.MinHeight(RowHeightTwoLine), style.Padding(10, ScreenMargin, 10, left), style.Gap(rowGap), style.Align(style.Center)).
				Role(ui.RoleButton).Label(fmt.Sprintf("%s, %d added, %d deleted", name, add, del)).
				OnClick(func() {
					mygo.Haptics.Selection()
					open()
				})
			PressFill(row, theme.Palette{}).Children(func() {
				ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2)).Children(func() {
					Label(RowTitle, base, style.Color{}).Style(style.MaxLines(2))
					if dir != "" {
						Label(Meta, dir, style.Color{}).Style(style.MaxLines(2))
					}
					if note != "" {
						Label(Meta, note, theme.ToneInk(theme.ToneWarning))
					}
				})
				changeStat(add, del)
			})
		})
	})
}

func changeStat(add, del int) {
	ui.Row().Style(style.Gap(6), style.NoShrink(true)).Children(func() {
		theme.Tabular(Label(MetaStrong, fmt.Sprintf("+%d", add), theme.Roles.DiffAdd))
		theme.Tabular(Label(MetaStrong, fmt.Sprintf("−%d", del), theme.Roles.DiffDel))
	})
}

// viewedButton is the desktop's check box of a file that was viewed.
func viewedButton(f protocol.PullDiffFile, view func()) {
	label := "Mark " + f.Path + " as viewed"
	if f.Viewed {
		label = "Mark " + f.Path + " as not viewed"
	}
	ui.ButtonBase().Key("viewed").Label(label).
		Style(style.Width(HitMin), style.Height(HitMin), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).
		OnClick(func() {
			mygo.Haptics.Selection()
			view()
		}).
		Children(func() {
			box := ui.Box().Style(style.Width(IconRow), style.Height(IconRow), style.Align(style.Center), style.Justify(style.Center), style.Radius(theme.KbdRadius), style.BorderWidth(theme.HairlineWidth), style.BorderColor(func() style.Color { return theme.Current().BorderStrong }))
			if f.Viewed {
				accent := func() style.Color { return theme.Current().Accent }
				box.Style(style.Background(accent), style.BorderColor(accent)).Children(func() { theme.Icon("checkmark", 12, theme.Roles.AccentText) })
			}
		})
}

func renderPullFile(st *state.AppState, ps *pullsUI, id, name string) {
	file := func() (f protocol.PullDiffFile, ok bool) {
		_ = ps.DiffRev.Get()
		files := ps.DiffFiles[id]
		if i := slices.IndexFunc(files, func(f protocol.PullDiffFile) bool { return f.Path == name }); i >= 0 {
			return files[i], true
		}
		return protocol.PullDiffFile{DiffFile: protocol.DiffFile{Path: name}}, false
	}
	withPullDiff(st, ps, id, func(func()) {
		ui.Column().Key("mobile-pull-file").Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Dynamic(func() {
				f, ok := file()
				changedFileHead(f.DiffFile, ok, func() { viewedButton(f, func() { ps.ToggleViewed(st, id, name) }) })
			})
			theme.Divider()
			changedFileDiff(st, func() (protocol.DiffFile, bool) { f, ok := file(); return f.DiffFile, ok }, func() (string, string) { return changedNoMore, "The changes were updated since." }, func(f protocol.DiffFile) *editor.DiffState {
				return pulls.DiffOf(protocol.PullDiffFile{DiffFile: f}, 0)
			})
			key := pulls.FileDraft(id, name)
			commentBar("mobile-pull-file-comment", ps.Drafts(key).Comment, ps.Commenting(key), func() { ps.PostFileComment(st, id, name) })
		})
	})
}

// changedFileHead has the whole path of a file, and how much changed if it is
// still among the changed ones. lead is as in changedFileRow.
func changedFileHead(f protocol.DiffFile, changed bool, lead func()) {
	left := ScreenMargin
	if lead != nil && changed {
		left = 4
	}
	ui.Row().Style(style.Width(style.Fill), style.MinHeight(HitMin), style.Padding(4, ScreenMargin, 4, left), style.Gap(4), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		if lead != nil && changed {
			lead()
		}
		Label(Mono, f.Path, style.Color{}).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.MaxLines(3))
		if changed {
			changeStat(f.Additions, f.Deletions)
		}
	})
}

const changedNoMore = "This file isn't changed any more"

// changedFileDiff shows the diff of a file, as view makes it, in one column:
// two don't fit. gone says what it means if the file isn't there.
func changedFileDiff(st *state.AppState, file func() (protocol.DiffFile, bool), gone func() (title, body string), view func(protocol.DiffFile) *editor.DiffState) {
	type shown struct {
		path, old, new, patch string
		binary, ok            bool
	}
	ui.Box().Style(style.Grow(1), style.Basis(0), style.Width(style.Fill), style.Overflow(style.Clip)).Children(func() {
		// A mark as viewed must not build the diff again.
		ui.DynamicOn(func() shown {
			f, ok := file()
			return shown{f.Path, f.OldContent, f.NewContent, f.Patch, f.Binary, ok}
		}, func(t shown) {
			if !t.ok {
				title, body := gone()
				EmptyState(theme.EmptyStateSpec{Icon: "doc.text", Title: title, Body: body})
				return
			}
			if t.binary || t.old+t.new+t.patch == "" {
				EmptyState(theme.EmptyStateSpec{Icon: "doc.text", Title: "No text to show", Body: "It is empty, binary or too large."})
				return
			}
			d := view(protocol.DiffFile{Path: t.path, OldContent: t.old, NewContent: t.new, Patch: t.patch})
			d.Font, d.LineHeight = editor.Font{Family: "monospace", Size: max(st.Preferences.CodeFontSize, 12)}, 1.45
			d.Layout, d.Wrap = editor.DiffUnified, true
			editor.DiffView(d).Key("mobile-file-diff").Style(style.Width(style.Fill), style.Height(style.Fill))
		})
	})
}

// renderPullChatSheet starts a thread on the pull request.
func renderPullChatSheet(st *state.AppState, s *Shell, ps *pullsUI, id string) {
	ui.OnCleanup(func() { ps.chat.Set(false) })
	Sheet(s, ps.chat, SheetSpec{Detents: []float32{0.7}, Label: "Chat with Nova"}, func() {
		// The button is up here, so that the keyboard doesn't cover it.
		ui.Row().Style(style.Width(style.Fill), style.Padding(0, ScreenMargin, 8, ScreenMargin), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			Label(SheetTitle, "Chat with Nova", style.Color{}).Style(style.Grow(1), style.Basis(0), style.SingleLine(true)).Role(ui.RoleHeading).Level(1)
			Button("mobile-pull-chat-start", ButtonSpec{Variant: ButtonPrimary, Compact: true, Label: "Start", AccessLabel: "Open in Thread"}).OnClick(func() {
				mygo.Haptics.Light()
				// After a failure the text is still there, and a message says why.
				ps.chat.Set(false)
				ps.StartThread(st, id, func(threadID string) {
					if s.Page == (PageRef{pullsPage, id}) && s.ActiveTab == TabMore && s.ActiveThreadID == "" && !s.anySheetOpen() {
						s.openThread(st, threadID)
					}
				})
			})
		})
		ui.ScrollView().Key("mobile-pull-chat-scroll").Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
			sheetInset().Style(style.Gap(12)).Children(func() {
				textBox("mobile-pull-chat-text", ps.Drafts(id).Chat, "Ask Nova to review diffs, explain changes, or fix failing checks…", "Prompt", 4, 10)
				ui.Dynamic(func() {
					_ = st.Track(state.DomainData)
					if pr := pulls.Find(st, id); pr != nil {
						Label(Meta, fmt.Sprintf("A new thread starts with #%d (%s → %s). Without a text, it reviews the pull request.", pr.Number, pr.HeadBranch, pr.BaseBranch), style.Color{})
					}
				})
			})
		})
	})
}
