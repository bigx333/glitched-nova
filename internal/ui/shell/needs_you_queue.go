package shell

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const (
	needsYouCaughtUpToast = "All caught up — no threads need you"
	needsYouMaxMenuWidth  = 340
)

func isCaptainThread(st *state.AppState, th protocol.Thread) bool {
	if th.Kind == protocol.ThreadKindCaptain {
		return true
	}
	if st == nil || th.ID == "" {
		return false
	}
	for _, capThread := range st.Captains {
		if capThread.ID == th.ID {
			return true
		}
	}
	return false
}

// AttentionThreads returns all non-archived threads (including Captains) where
// threadNeedsAttention(st, th) is true, ordered deterministically:
// Captains first, then regular threads, sorted by UpdatedAt descending
// (tie-breaking by ID ascending).
func AttentionThreads(st *state.AppState) []protocol.Thread {
	if st == nil {
		return nil
	}

	captainIDs := make(map[string]struct{}, len(st.Captains))
	for _, capThread := range st.Captains {
		if capThread.ID != "" {
			captainIDs[capThread.ID] = struct{}{}
		}
	}

	var out []protocol.Thread
	for _, th := range collectNonArchivedThreads(st) {
		if threadNeedsAttention(st, th) {
			out = append(out, th)
		}
	}

	isCap := func(th protocol.Thread) bool {
		if th.Kind == protocol.ThreadKindCaptain {
			return true
		}
		_, ok := captainIDs[th.ID]
		return ok
	}

	slices.SortFunc(out, func(a, b protocol.Thread) int {
		aCap := isCap(a)
		bCap := isCap(b)
		if aCap != bCap {
			if aCap {
				return -1
			}
			return 1
		}
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out
}

// JumpToNextNeedsYou cycles through AttentionThreads(st). If the active route
// is RouteThread pointing at one of those threads, it opens the next thread in
// the ring (wrapping around to index 0); otherwise it opens index 0. Returns
// false if no threads currently need attention.
func JumpToNextNeedsYou(st *state.AppState) bool {
	if st == nil {
		return false
	}
	queue := AttentionThreads(st)
	if len(queue) == 0 {
		return false
	}

	target := queue[0]
	route := st.ActiveRoute()
	if route.Kind == state.RouteThread && route.ID != "" {
		for i, th := range queue {
			if th.ID == route.ID {
				target = queue[(i+1)%len(queue)]
				break
			}
		}
	}

	st.OpenOrFocusThread(target.ID)
	return true
}

func jumpToNextNeedsYouWithFeedback(st *state.AppState) bool {
	if JumpToNextNeedsYou(st) {
		return true
	}
	if st != nil {
		st.PushToast(state.ToastInfo, needsYouCaughtUpToast, "")
	}
	return false
}

func needsYouCountSubtitle(count int) string {
	switch count {
	case 0:
		return "No pending requests"
	case 1:
		return "1 thread waiting for input"
	default:
		return fmt.Sprintf("%d threads waiting for input", count)
	}
}

func needsYouDisplayTitle(th protocol.Thread) string {
	if title := strings.TrimSpace(th.Title); title != "" {
		return title
	}
	return "Untitled thread"
}

// NeedsYouPill renders a sleek, compact clickable accent pill in DesktopTabStrip
// whenever one or more Captains or threads need user attention. Clicking opens
// an anchored popover menu listing every waiting Captain/thread with its exact
// attention label and a quick "Jump to next" ring action.
func NeedsYouPill(c *ui.Context, st *state.AppState) ui.Element {
	if st == nil {
		return ui.Element{}
	}
	queue := AttentionThreads(st)
	if len(queue) == 0 {
		return ui.Element{}
	}

	p := theme.Current(c)
	label := fmt.Sprintf("%d Needs you", len(queue))
	tooltip := fmt.Sprintf("%s — click to jump or press ⇧⌘U", needsYouCountSubtitle(len(queue)))

	bg := p.WarningSoft
	hoverBg := p.Warning.Alpha(0.22)
	borderColor := p.Warning.Alpha(0.32)
	dotColor := p.Warning
	textColor := p.Warning

	pill := ui.ButtonBase(c.Key("needs-you-pill")).
		Height(24).
		Padding(0, 8).
		AlignItems(ui.Center).
		Gap(5).
		Radius(theme.PillRadius).
		Background(bg).
		Border(theme.HairlineWidth, borderColor).
		Cursor(ui.CursorPointer).
		Tooltip(tooltip).
		Label(label).
		Shrink(0)

	if pill.Hovered() {
		pill.Background(hoverBg)
	}

	pill.Children(func() {
		ui.Box(c).Size(6, 6).Radius(3).Background(dotColor).Shrink(0)
		ui.Text(c, label).
			FontSize(11.5).
			FontWeight(600).
			FontFeatures("tnum").
			TextColor(textColor).
			SingleLine()
		theme.Icon(c, "chevron.down", 9.5, textColor.Alpha(0.8))
	})

	nextMods, nextKey, hasShortcut := ResolveShortcut(st, "thread.nextNeedsYou")
	if !hasShortcut {
		nextMods, nextKey = ui.Cmd|ui.Shift, ui.KeyU
	}

	pill.PopoverMenuButton(func(m *ui.Menu) {
		m.MaxWidth(needsYouMaxMenuWidth)
		route := st.ActiveRoute()
		for _, th := range queue {
			t := th
			title := needsYouDisplayTitle(t)
			isActive := route.Kind == state.RouteThread && route.ID == t.ID
			item := m.Item(title).
				ID("needs-you-" + t.ID).
				Subtitle(st.AttentionLabel(t)).
				Radio(isActive).
				Tooltip(st.AttentionTooltip(t))
			if isCaptainThread(st, t) {
				item.Trailing("Captain")
			}
			if item.Chosen() {
				st.OpenOrFocusThread(t.ID)
			}
		}
		m.Separator()
		if m.Item("Jump to next").
			ID("needs-you-jump-next").
			Shortcut(nextMods, nextKey).
			Chosen() {
			JumpToNextNeedsYou(st)
		}
	}, ui.PopoverMenuButtonOptions{
		At:   ui.AnchorBottomEnd,
		Self: ui.AnchorTopEnd,
	})

	return pill
}
