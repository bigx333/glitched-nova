package mobile

import (
	"fmt"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// addSubagents adds the subagents of th below its row: a line that counts them
// and, once a tap on it has unfolded them, a row for each. They start unfolded
// if the search found one of them.
func (v *inboxView) addSubagents(st *state.AppState, s *Shell, bucket string, th protocol.Thread, childrenOf func(string) []protocol.Thread, found bool) {
	if st.IsCaptain(th) {
		return
	}
	subs := state.SubagentTree(th.ID, childrenOf)
	if len(subs) == 0 {
		return
	}
	count, needYou, working := countOf(len(subs), "subagent"), 0, 0
	for _, sub := range subs {
		if threadNeedsYou(st, sub.Thread) {
			needYou++
		} else if threadRunning(sub.Thread) {
			working++
		}
	}
	if needYou > 0 {
		count += fmt.Sprintf(" · %d Needs you", needYou)
	}
	if working > 0 {
		count += fmt.Sprintf(" · %d working", working)
	}
	key, gu := "subagents-"+th.ID, perHub(s, newGroupsUI)
	open := gu.subagents[th.ID]
	if strings.TrimSpace(s.SearchQuery) != "" {
		if folded, set := gu.foldsFor(s.SearchQuery)[key]; set {
			open = !folded
		} else {
			open = open || found
		}
	}
	v.items = append(v.items, inboxItem{key: key, bucket: bucket, under: th.ID, title: threadDisplayTitle(th), count: count, open: open, needsYou: needYou > 0})
	if !open {
		return
	}
	for _, sub := range subs {
		v.threads[sub.ID] = sub.Thread
		// It can show twice: under its parent too, if that needs the user.
		v.items = append(v.items, inboxItem{key: "subagent-" + th.ID + "-" + sub.ID, bucket: bucket, under: th.ID, id: sub.ID, depth: sub.Depth})
	}
}

// renderSubagentsLine counts the subagents of a thread, which a tap folds or
// unfolds.
func renderSubagentsLine(s *Shell, it inboxItem) {
	says, chevron := "collapsed", "chevron.right"
	if it.open {
		says, chevron = "expanded", "chevron.down"
	}
	row := ui.Row().Key("subagents-"+it.under).
		Style(style.Width(style.Fill), style.MinHeight(HitMin), style.Padding(0, ScreenMargin, 0, ScreenMargin+IconRow+rowGap), style.Gap(6), style.Align(style.Center)).
		Role(ui.RoleButton).Label(fmt.Sprintf("%s, %s, %s", it.title, it.count, says)).
		OnClick(func() {
			mygo.Haptics.Selection()
			if gu := perHub(s, newGroupsUI); strings.TrimSpace(s.SearchQuery) != "" {
				gu.foldsFor(s.SearchQuery)[it.key] = it.open
			} else {
				gu.subagents[it.under] = !it.open
			}
			s.touch()
		})
	PressFill(row, theme.Current()).Children(func() {
		Label(Meta, it.count, style.Color{}).Style(style.MaxLines(2), style.Grow(1), style.Basis(0), style.MinWidth(0), style.TextColor(func() style.Color {
			if it.needsYou {
				return theme.Current().WarningInk
			}
			return theme.Current().TextMuted
		}))
		theme.Icon(chevron, 12, style.Palette.TextMuted).Style(style.NoShrink(true))
	})
}

// renderSubagentRow draws a subagent below its thread, further in the deeper it
// is.
func renderSubagentRow(st *state.AppState, s *Shell, sub protocol.Thread, depth int) {
	p := theme.Current()
	title, meta, ink := sub.Title, state.SubagentLine(sub), theme.Roles.TextMuted
	if title == "" {
		title = "Subagent"
	}
	if threadNeedsYou(st, sub) {
		meta, ink = st.AttentionLabel(sub), theme.ToneInk(theme.ToneWarning)
	}
	place, status := st.HostPlace(sub.HostID), threadStatus(st, state.SubagentForGlyph(sub))
	says := meta
	if says == "" { // only the glyph says it
		if _, says = agentStatus(st, sub); status == StatusSettled {
			says = "Done"
		}
	}
	row := ui.Row().Key("subagent-"+sub.ID).
		Style(style.Width(style.Fill), style.MinHeight(RowHeightTwoLine), style.Padding(6, ScreenMargin, 6, ScreenMargin+IconRow+rowGap+float32(depth)*12), style.Gap(rowGap), style.Align(style.Center)).
		Role(ui.RoleButton).Label(title + ", " + says + ", " + place.Description()).
		OnClick(func() {
			mygo.Haptics.Selection()
			s.openFromList(st, sub.ID)
		})
	s.markOnScreen(st, row, sub.ID)
	PressFill(row, p).Children(func() {
		StatusGlyph(status)
		ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(2)).Children(func() {
			Label(RowTitle, title, theme.Roles.TextSecondary).Style(style.SingleLine(true), style.Width(style.Fill))
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() { metaWithPlace(meta, ink, place) })
		})
	})
}
