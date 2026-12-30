package mobile

import (
	"fmt"
	"slices"
	"strconv"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// issuePicking is the selection of several issues in the list, to change them
// at once. A long press on an issue starts it, as does Select.
type issuePicking struct {
	on    *ui.Signal[bool]
	ids   *ui.Signal[[]string]
	sheet *ui.Signal[bool]   // what to do with them
	step  *ui.Signal[string] // the list it shows: "", "status" or "priority"
}

func newIssuePicking() issuePicking {
	return issuePicking{on: ui.NewSignal(false), ids: ui.NewSignalFunc([]string(nil), slices.Equal), sheet: ui.NewSignal(false), step: ui.NewSignal("")}
}

// start begins to select, with the issue id if it isn't "".
func (p issuePicking) start(id string) {
	p.ids.Set(nil)
	if id != "" {
		p.ids.Set([]string{id})
	}
	p.on.Set(true)
}

func (p issuePicking) stop() {
	p.sheet.Set(false)
	p.on.Set(false)
	p.ids.Set(nil)
}

// keep ends the selection, or leaves only the issues in it that a change
// skipped.
func (p issuePicking) keep(skipped []string) {
	p.sheet.Set(false)
	p.ids.Set(skipped)
	p.on.Set(len(skipped) > 0)
}

func (p issuePicking) has(id string) bool { return slices.Contains(p.ids.Get(), id) }

func (p issuePicking) toggle(id string) {
	ids := slices.Clone(p.ids.Peek())
	if i := slices.Index(ids, id); i >= 0 {
		p.ids.Set(slices.Delete(ids, i, i+1))
	} else {
		p.ids.Set(append(ids, id))
	}
}

// of returns the selected issues that the list shows. One that a filter hides
// is not changed unseen.
func (p issuePicking) of(view *ui.Memo[issuesView]) *ui.Memo[[]string] {
	return ui.NewMemoFunc(func() []string {
		picked := p.ids.Get()
		return slices.DeleteFunc(view.Get().shown(), func(id string) bool { return !slices.Contains(picked, id) })
	}, slices.Equal)
}

// shown lists the issues that have a row.
func (v issuesView) shown() []string {
	var ids []string
	for _, g := range v.groups {
		for _, row := range g.rows {
			ids = append(ids, row.id)
		}
	}
	return ids
}

// pickCircle is the box of a row that can be selected.
func pickCircle(on func() bool) {
	ui.Box().Style(
		style.Width(IconRow), style.Height(IconRow), style.Radius(IconRow/2), style.NoShrink(true),
		style.Align(style.Center), style.Justify(style.Center),
		style.BorderWidth(func() float32 {
			if on() {
				return 0
			}
			return 1.5
		}),
		style.BorderColor(func() style.Color { return theme.Current().TextFaint }),
		style.Background(func() style.Color {
			if on() {
				return theme.Current().Accent
			}
			return style.Transparent
		}),
	).Children(func() {
		ui.Dynamic(func() {
			if on() {
				theme.Icon("checkmark", 12, theme.Roles.AccentText)
			}
		})
	})
}

// renderIssuePickBar is under the list while issues are selected.
func renderIssuePickBar(s *Shell, view *ui.Memo[issuesView], picked *ui.Memo[[]string]) {
	p := s.issues.picking
	ui.Shortcut(0, ui.KeyEscape, func() { // Android's back too.
		if !s.anySheetOpen() {
			p.stop()
		}
	})
	// On the board, All is about the column on the screen.
	page := func() []string {
		if b := s.issues.board; b.on.Get() {
			return issuesView{groups: []issueGroup{view.Get().group(b.column.Get())}}.shown()
		}
		return view.Get().shown()
	}
	all := func() bool {
		return len(page()) > 0 && !slices.ContainsFunc(page(), func(id string) bool { return !p.has(id) })
	}
	ui.Column().Key("mobile-issues-picking").
		Style(style.Width(style.Fill), style.NoShrink(true), style.Background(func() style.Color { return theme.Current().Panel })).
		Children(func() {
			theme.Divider()
			ui.Row().Style(style.Width(style.Fill), style.Padding(6, ScreenMargin, 6, 4), style.Gap(4), style.Align(style.Center)).Children(func() {
				Button("mobile-issues-pick-done", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Cancel", AccessLabel: "Stop selecting"}).OnClick(p.stop)
				theme.Tabular(LabelBind(MetaStrong, func() string { return fmt.Sprintf("%d selected", len(picked.Get())) }, style.Color{})).
					Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.SingleLine(true), style.TextAlign(style.Center))
				ui.DynamicOn(all, func(all bool) {
					label, access := "All", "Select all shown"
					if all {
						label, access = "None", "Select none"
					}
					Button("mobile-issues-pick-all", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: label, AccessLabel: access}).OnClick(func() {
						mygo.Haptics.Selection()
						here := ui.Untrack(page)
						ids := picked.Peek()
						if s.issues.board.on.Peek() {
							ids = p.ids.Peek() // also those of other columns that a filter hides
						}
						ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return slices.Contains(here, id) })
						if !all {
							ids = append(ids, here...)
						}
						p.ids.Set(ids)
					})
				})
				ui.DynamicOn(func() bool { return len(picked.Get()) == 0 }, func(none bool) {
					Button("mobile-issues-pick-actions", ButtonSpec{Variant: ButtonPrimary, Compact: true, Label: "Change", AccessLabel: "Change selected issues", Disabled: none}).OnClick(func() {
						if !none {
							mygo.Haptics.Selection()
							p.step.Set("")
							p.sheet.Set(true)
						}
					})
				})
			})
		})
}

// renderIssuePickSheet has what the desktop's bar for selected issues has.
func renderIssuePickSheet(st *state.AppState, s *Shell, is *issuesUI, picked *ui.Memo[[]string]) {
	p := is.picking
	row := func(key, title string, leading, do func()) {
		GroupRow("mobile-issues-pick-"+key, GroupRowSpec{Title: title, Leading: leading}).OnClick(func() {
			mygo.Haptics.Selection()
			do()
		})
	}
	Sheet(s, p.sheet, SheetSpec{Detents: []float32{0.6}, Label: "Change selected issues"}, func() {
		ui.ScrollView().Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
			sheetInset().Children(func() {
				ui.Dynamic(func() {
					_ = st.Track(state.DomainData)
					ids, step := picked.Get(), p.step.Get()
					title := map[string]string{"status": "Set status", "priority": "Set priority"}[step]
					Label(SheetTitle, nonEmpty(title, issuesSelected(len(ids))), style.Color{}).Role(ui.RoleHeading).Level(1).Style(style.Padding(4, 0, 16, 0))
					Group(func() {
						switch step {
						case "status":
							for _, ws := range st.OrderedIssueStates() {
								row("to-"+ws.ID, ws.Name, func() { theme.Dot(state.IssueStateColor(theme.Current(), ws)) }, func() {
									p.keep(st.MoveIssues(ids, ws.ID))
								})
							}
						case "priority":
							for _, pr := range state.IssuePriorities {
								row("priority-"+strconv.Itoa(int(pr)), state.IssuePriorityLabel(pr), func() { issuePriorityIcon(pr) }, func() {
									p.keep(st.SetIssuesPriority(ids, pr))
								})
							}
						default:
							tile := func(icon string, svg *ui.SVG) func() { return func() { IconTile(icon, svg) } }
							row("status", "Set status", tile("circle.inset.filled", nil), func() { p.step.Set("status") })
							row("priority", "Set priority", tile("exclamationmark.triangle", nil), func() { p.step.Set("priority") })
							row("archive", "Archive", tile("", archiveSVG), func() { p.keep(st.ArchiveIssues(ids)) })
							row("delete", "Delete", tile("xmark", nil), func() {
								p.sheet.Set(false)
								st.AskDeleteIssues(picked.Peek, p.stop)
							})
						}
					})
				})
			})
		})
	})
}

func issuesSelected(n int) string {
	if n == 1 {
		return "1 issue selected"
	}
	return fmt.Sprintf("%d issues selected", n)
}
