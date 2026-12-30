package mobile

import (
	"fmt"
	"path"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/timeline"
)

// openDiffFromChat opens the present changes of a thread, at the file that its
// agent calls name if that isn't "".
func (s *Shell) openDiffFromChat(st *state.AppState, threadID, name string) {
	file := ""
	if name != "" {
		var ok bool
		if file, ok = panes.ChangedPath(st, threadID, name); !ok {
			st.PushToast(state.ToastInfo, "No changes to show", name+" isn’t among this thread’s changes.")
			return
		}
	}
	perHub(s, newDiffsUI).of(threadID).Show(protocol.DiffScopeUncommitted, -1)
	s.openDiffs(st, threadID, file)
}

// diffCardFiles is how many rows a card of changed files has at most.
const diffCardFiles = 5

// renderDiffCard lists the files that an agent changed. Each opens its diff.
func renderDiffCard(st *state.AppState, s *Shell, threadID string, e timeline.Entry) {
	files, more := e.DiffPaths, 0
	if len(files) > diffCardFiles {
		more = len(files) - diffCardFiles + 1
		files = files[:diffCardFiles-1]
	}
	row := func(first, last bool, label, name, folder, open string) {
		cardRow(ui.Column(), first, last).Children(func() {
			if !first {
				theme.Divider().Style(style.Margin(0, 0, 0, ScreenMargin+theme.IconControl+rowGap))
			}
			PressFill(ui.Row().Role(ui.RoleButton).Label(label).
				Style(style.Width(style.Fill), style.MinHeight(RowHeight), style.Padding(8, 12, 8, ScreenMargin), style.Gap(rowGap), style.Align(style.Center)).
				OnClick(func() {
					mygo.Haptics.Selection()
					s.openDiffFromChat(st, threadID, open)
				}), theme.Palette{}).Children(func() {
				theme.Icon("doc.on.doc", theme.IconControl, theme.Current().TextMuted).Style(style.NoShrink(true))
				ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2)).Children(func() {
					Label(RowTitle, name, style.Color{}).Style(style.MaxLines(2))
					if folder != "" {
						Label(Meta, folder, style.Color{}).Style(style.MaxLines(2))
					}
				})
				theme.Icon("chevron.right", 12, theme.Current().TextFaint).Style(style.NoShrink(true))
			})
		})
	}
	ui.Column().Key("m-diffs-" + e.Key).Style(style.Width(style.Fill)).Children(func() {
		ui.DynamicOnFunc(func() []string {
			_ = st.Track(state.DomainThreads, state.DomainData) // the thread's folder
			shown := slices.Clone(files)
			for i, file := range files {
				if inside, ok := panes.ChangedPath(st, threadID, file); ok && strings.HasPrefix(inside, "./") {
					shown[i] = strings.TrimPrefix(inside, "./")
				}
			}
			return shown
		}, func(names []string) {
			for i, file := range files {
				shown := names[i]
				folder, name := path.Split(shown)
				row(i == 0, more == 0 && i == len(files)-1, "Open diff for "+shown, name, folder, file)
			}
			if more > 0 {
				row(false, true, "Open all changes", fmt.Sprintf("%d more files", more), "", "")
			}
		}, slices.Equal)
	})
}
