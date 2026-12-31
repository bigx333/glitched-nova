package panes

import (
	"cmp"
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/diffpatch"
	"glitched-nova/internal/ui/theme"
)

// A permission card shows this many lines of what it would change until the user
// asks for all: as many as leave room for the buttons.
const (
	RequestedLines      = 14
	RequestedLinesPhone = 8
	requestedFiles      = 5
)

// RequestedFilesLook is what differs between the cards of the desktop and the phone.
type RequestedFilesLook struct {
	Path, Note func(text string, col style.Color) ui.Element
	FontSize   float32
	Lines      int // before the user asks for all
}

// RenderRequestedFiles draws the changes that a permission request asks for: all of
// them, or their beginning.
func RenderRequestedFiles(key string, files []protocol.RequestedFile, all func() bool, look RequestedFilesLook) {
	ui.Dynamic(func() {
		_ = theme.Current() // Its colors go into the diffs.
		shown, _, _ := shownRequestedFiles(files, look.Lines, all())
		partial := 0
		for _, f := range files {
			if f.Partial {
				partial++
			}
		}
		ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space8)).Children(func() {
			for i, f := range shown {
				ui.Column().Key(fmt.Sprintf("%s-file-%d", key, i)).
					Style(style.Width(style.Fill), style.NoShrink(true), style.Radius(theme.ControlRadius), style.Overflow(style.Clip), style.Background(func() style.Color { return theme.Current().CodeBg })).
					Children(func() {
						p := theme.Current()
						ui.Row().Style(style.Width(style.Fill), style.Padding(theme.Space8, theme.Space12), style.Gap(theme.Space8), style.Align(style.Center)).Children(func() {
							look.Path(requestedTitle(f), p.Text).Style(style.Grow(1), style.Basis(0), style.MinWidth(0))
							if f.Additions+f.Deletions > 0 {
								theme.Tabular(look.Path(fmt.Sprintf("+%d", f.Additions), p.DiffAdd)).Style(style.SingleLine(true), style.NoShrink(true))
								theme.Tabular(look.Path(fmt.Sprintf("-%d", f.Deletions), p.DiffDel)).Style(style.SingleLine(true), style.NoShrink(true))
							}
						})
						if f.Note != "" && !(f.Partial && partial == 1) { // One alone is next to the buttons.
							ui.Box().Style(style.Width(style.Fill), style.Padding(0, theme.Space12, theme.Space8, theme.Space12)).Children(func() {
								look.Note(f.Note, p.TextSecondary)
							})
						}
						if d := requestedDiff(f, look.FontSize); d != nil {
							editor.DiffView(d).Key("diff").Style(style.Width(style.Fill))
						}
					})
			}
		})
	})
}

func requestedTitle(f protocol.RequestedFile) string {
	switch f.Status {
	case "added":
		return "New file: " + f.Path
	case "deleted":
		return "Delete: " + f.Path
	case "renamed":
		return "Move: " + f.OldPath + " to " + f.Path
	}
	return f.Path
}

func requestedDiff(f protocol.RequestedFile, fontSize float32) *editor.DiffState {
	parsed, err := diffpatch.Parse("--- a/file\n+++ b/file\n" + f.Patch)
	if f.Patch == "" || err != nil || len(parsed) == 0 {
		return nil
	}
	parsed[0].OldName, parsed[0].NewName = cmp.Or(f.OldPath, f.Path), f.Path
	d := &editor.DiffState{
		Layout: editor.DiffUnified, Wrap: true, FitContent: true,
		Font: editor.Font{Family: "monospace", Size: fontSize}, LineHeight: 1.45,
		Theme: diffTheme(theme.Current()),
	}
	d.SetPatch(parsed[0])
	return d
}

// RequestedFilesCut says, for the place next to the buttons, what the card leaves
// out of files, or "" if it shows all. room is how many lines it shows at first,
// more whether it can show more.
func RequestedFilesCut(files []protocol.RequestedFile, room int, all bool) (notice string, more bool) {
	shown, lines, cut := shownRequestedFiles(files, room, all)
	var parts []string
	switch {
	case cut && all:
		notice = "This change is too long to show here whole. Its end is missing."
	case cut:
		parts = append(parts, fmt.Sprintf("more than %d lines", lines))
	case lines == 1:
		parts = append(parts, "1 line")
	case lines > 0:
		parts = append(parts, fmt.Sprintf("%d lines", lines))
	}
	switch n := len(files) - len(shown); {
	case n == 1:
		parts = append(parts, "1 file")
	case n > 1:
		parts = append(parts, fmt.Sprintf("%d files", n))
	}
	if len(parts) > 0 {
		notice, more = "Not shown yet: "+strings.Join(parts, " and ")+".", true
	}
	var notes []string
	for _, f := range files {
		if f.Partial {
			note := f.Note
			if len(files) > 1 {
				note = f.Path + ": " + note
			}
			notes = append(notes, note)
		}
	}
	switch len(notes) {
	case 0:
	case 1:
		notice += " " + notes[0]
	default:
		notice += fmt.Sprintf(" The lines of %d files don't show everything. Their notes say what is missing.", len(notes))
	}
	return strings.TrimSpace(notice), more
}

// shownRequestedFiles returns what the card shows of files, and how many lines of
// their patches it leaves out. cut says that the hub left out some more.
func shownRequestedFiles(files []protocol.RequestedFile, room int, all bool) (shown []protocol.RequestedFile, left int, cut bool) {
	for i, f := range files {
		cut = cut || f.Truncated
		if !all {
			patch, over := firstLines(f.Patch, room)
			room -= min(room, countLines(patch))
			left += over
			f.Patch = patch
			if i >= requestedFiles {
				continue
			}
		}
		shown = append(shown, f)
	}
	return shown, left, cut
}

func isHunkHeader(line string) bool { return strings.HasPrefix(line, "@@ ") }

func countLines(patch string) int {
	n := 0
	for l := range strings.Lines(patch) {
		if !isHunkHeader(l) && l[0] != '\\' {
			n++
		}
	}
	return n
}

// firstLines cuts patch after n lines, and returns how many it left out.
func firstLines(patch string, n int) (string, int) {
	total := countLines(patch)
	if total <= n {
		return patch, 0
	}
	end, seen := 0, 0
	for l := range strings.Lines(patch) {
		if !isHunkHeader(l) && l[0] != '\\' {
			if seen == n {
				break
			}
			seen++
		} else if seen == n {
			break
		}
		end += len(l)
	}
	return patch[:end], total - seen
}
