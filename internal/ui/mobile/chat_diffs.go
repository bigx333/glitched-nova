package mobile

import (
	"fmt"
	"path"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/timeline"
)

// threadFolder returns where a thread works, once the app knows.
func threadFolder(st *state.AppState, threadID string) string {
	_ = st.Track(state.DomainThreads, state.DomainData)
	_, root := panes.ThreadFolder(st, threadID)
	return root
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
					s.openDiffs(st, threadID, open)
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
		ui.DynamicOn(func() string { return threadFolder(st, threadID) }, func(top string) {
			for i, file := range files {
				shown := file
				if top != "" {
					shown = strings.TrimPrefix(file, top+"/")
				}
				folder, name := path.Split(shown)
				row(i == 0, more == 0 && i == len(files)-1, "Open diff for "+shown, name, folder, file)
			}
			if more > 0 {
				row(false, true, "Open all changes", fmt.Sprintf("%d more files", more), "", "")
			}
		})
	})
}
