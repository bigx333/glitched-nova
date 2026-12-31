package thread

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

func canonicalThreadHost(st *state.AppState, hostID string) string {
	trimmed := strings.TrimSpace(hostID)
	if trimmed == "" || trimmed == "local" {
		return ""
	}
	if st != nil && !st.IsRemoteHost(trimmed) {
		return ""
	}
	return trimmed
}

func composerTargetHost(st *state.AppState, newHostID, currentThreadID string) string {
	if currentThreadID != "" {
		if cur, ok := st.FindThread(currentThreadID); ok && cur != nil {
			return canonicalThreadHost(st, cur.HostID)
		}
		return ""
	}
	return canonicalThreadHost(st, newHostID)
}

// linkableThread resolves draggedID to a thread the composer of
// currentThreadID ("" on Home) may link: a known, launched thread on the
// same host daemon as the target chat, other than the current one.
func linkableThread(st *state.AppState, cs *composerState, currentThreadID, draggedID string) (protocol.LinkedThreadRef, bool) {
	newHostID := ""
	if cs != nil && cs.HostID != nil {
		newHostID = cs.HostID.Peek()
	}
	return LinkableThread(st, newHostID, currentThreadID, draggedID)
}

// LinkableThread is linkableThread for a composer whose new chat, when there is
// no currentThreadID, is to run on newHostID.
func LinkableThread(st *state.AppState, newHostID, currentThreadID, draggedID string) (protocol.LinkedThreadRef, bool) {
	if st == nil || draggedID == "" || state.IsPendingLaunchID(draggedID) || draggedID == currentThreadID {
		return protocol.LinkedThreadRef{}, false
	}
	th, ok := st.FindThread(draggedID)
	if !ok || th == nil {
		return protocol.LinkedThreadRef{}, false
	}
	if canonicalThreadHost(st, th.HostID) != composerTargetHost(st, newHostID, currentThreadID) {
		return protocol.LinkedThreadRef{}, false
	}
	return protocol.LinkedThreadRef{
		ThreadID:  th.ID,
		Title:     strings.TrimSpace(th.Title),
		Code:      th.Code,
		IsCaptain: th.Kind == protocol.ThreadKindCaptain,
	}, true
}

// stageLinkedThread adds draggedID to the composer's linked threads and
// focuses its text field. It reports whether the thread is linked now.
func stageLinkedThread(st *state.AppState, cs *composerState, currentThreadID, draggedID string) bool {
	ref, ok := linkableThread(st, cs, currentThreadID, draggedID)
	if !ok {
		return false
	}
	cs.LinkedThreads.Update(func(prev []protocol.LinkedThreadRef) []protocol.LinkedThreadRef {
		if slices.ContainsFunc(prev, func(r protocol.LinkedThreadRef) bool { return r.ThreadID == ref.ThreadID }) {
			return prev
		}
		return append(slices.Clone(prev), ref)
	})
	if cs.Editor.Valid() {
		cs.Editor.Focus()
	}
	return true
}

// attachThreadDropTarget makes el take sidebar threads dragged onto it and
// stage them as linked threads in cs, unless disabled.
func attachThreadDropTarget(el ui.Element, st *state.AppState, cs *composerState, currentThreadID string, disabled func() bool) {
	el.OnDragOver(func(d state.DragSidebarThread, over bool) {
		if over && !disabled() {
			_, over = linkableThread(st, cs, currentThreadID, d.ThreadID)
		}
		cs.ThreadDragOver.Set(over && !disabled())
	}).OnDrop(func(d state.DragSidebarThread, _ ui.Point) {
		cs.ThreadDragOver.Set(false)
		if !disabled() {
			stageLinkedThread(st, cs, currentThreadID, d.ThreadID)
		}
	})
}

// renderThreadDropOverlay shows that a thread dragged over the view will be
// linked. It draws over its parent and takes no input.
func renderThreadDropOverlay(key string, cs *composerState, pFn func() theme.Palette) {
	ui.Show(cs.ThreadDragOver.Get, func() {
		ui.Column().Key(key).
			Style(
				style.Position(style.Absolute), style.Top(0), style.Left(0), style.Right(0), style.Bottom(0),
				style.Align(style.Center),
				style.Padding(theme.Space24),
				style.BorderWidth(2),
				style.BorderColor(func() style.Color { return pFn().Accent }),
				style.Background(func() style.Color { return pFn().Accent.Alpha(0.06) }),
			).
			IgnoreInput(true).
			Children(func() {
				pill := ui.Row().Key(key + "-pill")
				theme.PopoverSurface(pill, ui.Untrack(pFn))
				pill.Style(
					style.Height(theme.SizeDefault.Height()),
					style.Padding(0, theme.Space12),
					style.Align(style.Center),
					style.Gap(theme.Space6),
					style.Radius(theme.PillRadius),
					theme.Enter(theme.EnterPop),
				).Children(func() {
					theme.Icon("link", 12, ui.Untrack(pFn).AccentInk)
					theme.SmallStrong.Apply(ui.Text("Drop to link thread")).
						Style(style.TextColor(func() style.Color { return pFn().Text }), style.SingleLine(true))
				})
			})
	})
}

// LinkedThreadTitle is ref's title, or a placeholder for its kind.
func LinkedThreadTitle(ref protocol.LinkedThreadRef) string {
	if t := strings.TrimSpace(ref.Title); t != "" {
		return t
	}
	if ref.IsCaptain {
		return "Untitled captain"
	}
	return "Untitled thread"
}

// LaunchTitle is what a new thread with prompt is called while it is set up. The
// hub names the thread itself.
func LaunchTitle(prompt string) string {
	links, body := protocol.SplitMessageLinkedThreads(prompt)
	title := strings.TrimSpace(body)
	if r := []rune(title); len(r) > 56 {
		title = string(r[:56]) + "…"
	}
	if title == "" && len(links) > 0 {
		title = "Linked: " + LinkedThreadTitle(links[0])
	}
	return cmp.Or(title, "New thread")
}

func LinkedThreadIcon(ref protocol.LinkedThreadRef) string {
	if ref.IsCaptain {
		return "crown"
	}
	return "bubble.left.and.bubble.right"
}

// renderLinkedThreadChips renders the composer's staged linked threads, each
// with a remove button.
func renderLinkedThreadChips(cs *composerState, keyPrefix string, pFn func() theme.Palette) {
	ui.For(cs.LinkedThreads.Get, func(r protocol.LinkedThreadRef) string { return r.ThreadID }, func(ref protocol.LinkedThreadRef) {
		title := LinkedThreadTitle(ref)
		ui.Row().Key(keyPrefix+"-link-"+ref.ThreadID).
			Style(
				style.Align(style.Center),
				style.Gap(theme.Space4),
				style.Height(theme.SizeCompact.Height()),
				style.Padding(0, theme.Space4, 0, theme.Space8),
				style.Radius(theme.PillRadius),
				style.Background(func() style.Color { return pFn().AccentSoft }),
			).
			Tooltip(title).
			Children(func() {
				theme.Icon(LinkedThreadIcon(ref), 12, ui.Untrack(pFn).AccentInk)
				theme.SmallStrong.Apply(ui.Text(title)).
					Style(style.TextColor(func() style.Color { return pFn().Text }), style.SingleLine(true), style.MaxWidth(220))
				rm := ui.ButtonBase().Key(keyPrefix+"-rmlink-"+ref.ThreadID).
					Style(
						style.Width(16),
						style.Height(16),
						style.Align(style.Center),
						style.Justify(style.Center),
						style.Radius(theme.PillRadius),
						style.Dynamic(func() style.Attr {
							return style.Hover(style.Background(pFn().Active))
						}),
						theme.HoverFade,
					).
					Label("Remove linked thread " + title)
				rm.OnClick(func() {
					cs.LinkedThreads.Update(func(prev []protocol.LinkedThreadRef) []protocol.LinkedThreadRef {
						return slices.DeleteFunc(slices.Clone(prev), func(r protocol.LinkedThreadRef) bool { return r.ThreadID == ref.ThreadID })
					})
				})
				rm.Children(func() {
					theme.Icon("xmark", 9, ui.Untrack(pFn).TextMuted)
				})
			})
	})
}

// renderSentLinkedThreads renders the threads a sent message links as chips
// that open them, titled from the live thread when it is known.
func renderSentLinkedThreads(st *state.AppState, keyPrefix string, refs []protocol.LinkedThreadRef, p theme.Palette) {
	ui.Row().Style(style.Wrap(true), style.Gap(theme.Space6)).Children(func() {
		for _, ref := range refs {
			if th, ok := st.FindThread(ref.ThreadID); ok && th != nil {
				if t := strings.TrimSpace(th.Title); t != "" {
					ref.Title = t
				}
				ref.IsCaptain = th.Kind == protocol.ThreadKindCaptain
			}
			title := LinkedThreadTitle(ref)
			targetID := ref.ThreadID
			chip := theme.ButtonFrame(keyPrefix+targetID, theme.ButtonSecondary, theme.SizeCompact, false).
				Style(style.Radius(theme.PillRadius)).
				Tooltip("Open " + title).
				Label("Open linked thread " + title)
			chip.OnClick(func() { st.OpenOrFocusThread(targetID) })
			chip.Children(func() {
				theme.Icon(LinkedThreadIcon(ref), 12, p.AccentInk)
				ui.Text(title).Style(style.SingleLine(true), style.MaxWidth(220))
			})
		}
	})
}

// linkedMessagePreview is text without its leading thread links, or a
// summary of them when they are all it holds.
func linkedMessagePreview(text string) string {
	refs, body := protocol.SplitMessageLinkedThreads(text)
	switch {
	case len(refs) == 0 || strings.TrimSpace(body) != "":
		return body
	case len(refs) == 1:
		return "Linked: " + LinkedThreadTitle(refs[0])
	default:
		return fmt.Sprintf("%d linked threads", len(refs))
	}
}
