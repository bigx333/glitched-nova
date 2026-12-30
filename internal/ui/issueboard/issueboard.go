// Package issueboard has what the board of issues shows on the desktop and on
// the phone: which issues a column has, and what is on a card.
package issueboard

import (
	"fmt"
	"slices"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// Column returns the issues in a workflow state, in the order they have.
func Column(issues []protocol.Issue, stateID string) []protocol.Issue {
	return slices.DeleteFunc(slices.Clone(issues), func(iss protocol.Issue) bool { return iss.StateID != stateID })
}

// Look draws the parts of a card at the size of the device.
type Look struct {
	Code, Title, Meta func(text string) ui.Element
	Chip              func(theme.ChipSpec) ui.Element
	Icon              float32 // the size of the icons
	// Corner, if any, takes the place of the priority's icon.
	Corner func()
}

// Card builds what is on the card of an issue, in the element that is the card.
func Card(st *state.AppState, iss protocol.Issue, look Look) {
	ui.Column().Style(style.Width(style.Fill), style.Gap(theme.Space6)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Height(theme.SizeCompact.Height()), style.Align(style.Center), style.Gap(theme.Space6)).Children(func() {
			look.Code(iss.Code).Style(style.SingleLine(true))
			ui.Box().Style(style.Grow(1))
			if look.Corner != nil {
				look.Corner()
				return
			}
			icon, col := state.IssuePriorityGlyph(theme.Current(), iss.Priority)
			theme.Icon(icon, look.Icon, col).Tooltip(state.IssuePriorityLabel(iss.Priority))
		})
		look.Title(iss.Title).Style(style.LineHeight(1.35), style.Width(style.Fill))
		if len(iss.LabelIDs) > 0 || iss.Assignee != "" || len(iss.LinkedThreadIDs) > 0 {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Wrap(true), style.Gap(theme.Space6), style.Margin(theme.Space2, 0, 0, 0)).Children(func() {
				Labels(st, iss.LabelIDs, look.Chip)
				ui.Box().Style(style.Grow(1))
				if n := len(iss.LinkedThreadIDs); n > 0 {
					Threads(n, look)
				}
				if iss.Assignee != "" {
					look.Meta(iss.Assignee).Style(style.SingleLine(true), style.MinWidth(0), style.Shrink(1)).Tooltip(iss.Assignee)
				}
			})
		}
	})
}

// Threads shows how many threads work on an issue.
func Threads(n int, look Look) {
	ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4), style.NoShrink(true)).Tooltip(fmt.Sprintf("%d linked threads", n)).Children(func() {
		theme.Icon("bubble.left.and.bubble.right", look.Icon, style.Palette.TextMuted)
		theme.Tabular(look.Meta(fmt.Sprint(n)))
	})
}

// Labels draws an issue's labels as dot chips, at most two then +n.
func Labels(st *state.AppState, ids []string, chip func(theme.ChipSpec) ui.Element) {
	fallback := ui.Untrack(theme.Current).Info
	var names []string
	var hues []style.Color
	for _, lb := range st.IssueLabelsOf(ids) {
		hue, ok := theme.ParseHex(lb.Color)
		if !ok {
			hue = fallback
		}
		names, hues = append(names, lb.Name), append(hues, hue)
	}
	theme.DotChips(names, hues, chip)
}
