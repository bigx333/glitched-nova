package shell

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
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
func NeedsYouPill(st *state.AppState) ui.Element {
	if st == nil {
		return ui.Element{}
	}
	queue := AttentionThreads(st)
	if len(queue) == 0 {
		return ui.Element{}
	}

	p := theme.Current()
	tone := p.Tone(theme.ToneWarning)
	label := fmt.Sprintf("%d Needs you", len(queue))
	tooltip := fmt.Sprintf("%s — click to jump or press ⇧⌘U", needsYouCountSubtitle(len(queue)))

	// TODO(mygo 1.0): .Height(theme.SizeCompact.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): .Background(tone.Soft) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
	pill := ui.ButtonBase().Key("needs-you-pill").
		Style(s.Height(theme.SizeCompact.Height()), s.Padding(0, theme.Space6, 0, theme.Space8), s.Align(s.Center), s.Gap(theme.Space4), s.Radius(theme.PillRadius), s.Background(tone.Soft), s.Cursor(s.CursorPointer), s.NoShrink(true)).Transition(theme.HoverFade).
		Tooltip(tooltip).
		Label(label)

	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	// TODO(mygo 1.0): Pressed() is gone: style the press with s.Pressed(…), or use .OnPointer
	if pill.Hovered() || pill.Pressed() {
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		pill.Background(tone.Solid.Alpha(0.2))
	}

	pill.Children(func() {
		theme.Tabular(theme.Label(theme.SmallStrong, label, tone.Ink)).SingleLine()
		theme.Icon("chevron.down", 9, tone.Ink)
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
		At:   s.AnchorBottomEnd,
		Self: s.AnchorTopEnd,
	})

	return pill
}
