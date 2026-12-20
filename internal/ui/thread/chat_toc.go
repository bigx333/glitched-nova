package thread

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// The waveform is one continuous drawing over individually focusable messages.
const (
	tocMinUserMessages = 3
	tocMaxRailTicks    = 20
	// tocMinPaneWidth hides the rail when the chat pane can't fit it beside
	// the reading column without crowding it.
	tocMinPaneWidth float32 = 600

	tocRailWidth       float32 = 28
	tocPanelWidth      float32 = 292
	tocPanelListMax    float32 = 256
	tocHistoryPage             = 200
	tocPreviewMaxRunes         = 280
)

type tocRole uint8

const (
	tocRoleUser tocRole = iota
	tocRoleAgent
)

// Popover tab selection stored in chatViewState.TocTab; empty follows the
// active item.
const (
	tocTabAuto  = ""
	tocTabUser  = "user"
	tocTabAgent = "agent"
)

type tocItem struct {
	EntryIdx  int
	MessageID string
	Role      tocRole
	Label     string
}

// tocItemsFromEntries lists the user and agent messages of the timeline in
// order, skipping tools, diffs, reasoning and agent messages without text.
func tocItemsFromEntries(entries []timelineEntry, msgs []protocol.Message) []tocItem {
	var items []tocItem
	for i, e := range entries {
		if e.Kind != entryUserMessage && e.Kind != entryAgentMessage {
			continue
		}
		if e.MessageIdx < 0 || e.MessageIdx >= len(msgs) {
			continue
		}
		m := msgs[e.MessageIdx]
		label := tocPreviewLabel(m)
		role := tocRoleUser
		if e.Kind == entryAgentMessage {
			role = tocRoleAgent
			if label == "" {
				continue
			}
		}
		if label == "" {
			label = "Message"
		}
		items = append(items, tocItem{EntryIdx: i, MessageID: m.ID, Role: role, Label: label})
	}
	return items
}

// tocPreviewLabel is the message text with whitespace collapsed, or an
// attachment summary for attachment-only messages; empty when it has neither.
func tocPreviewLabel(m protocol.Message) string {
	text := linkedMessagePreview(m.Text)
	if strings.TrimSpace(text) == "" {
		for _, part := range m.Parts {
			if part.Type == "text" && strings.TrimSpace(part.Text) != "" {
				text = part.Text
				break
			}
		}
	}
	if label := strings.Join(strings.Fields(text), " "); label != "" {
		if r := []rune(label); len(r) > tocPreviewMaxRunes {
			label = string(r[:tocPreviewMaxRunes]) + "…"
		}
		return label
	}
	images, files := 0, 0
	count := func(mime string) {
		if strings.HasPrefix(mime, "image/") {
			images++
		} else {
			files++
		}
	}
	if len(m.Attachments) > 0 {
		for _, a := range m.Attachments {
			count(a.MimeType)
		}
	} else {
		for _, part := range m.Parts {
			if part.Type == "attachment" {
				count(part.MimeType)
			}
		}
	}
	return tocAttachmentLabel(images, files)
}

func tocAttachmentLabel(images, files int) string {
	switch total := images + files; {
	case total == 0:
		return ""
	case total == 1 && images == 1:
		return "Image attachment"
	case total == 1:
		return "File attachment"
	default:
		return fmt.Sprintf("%d attachments", total)
	}
}

func tocUserCount(items []tocItem) int {
	n := 0
	for _, it := range items {
		if it.Role == tocRoleUser {
			n++
		}
	}
	return n
}

// tocRailVisible reports whether the rail shows: at least three user
// messages, and a chat pane wide enough (0 means not laid out yet).
func tocRailVisible(items []tocItem, paneWidth float32) bool {
	if tocUserCount(items) < tocMinUserMessages {
		return false
	}
	return paneWidth == 0 || paneWidth >= tocMinPaneWidth
}

// tocActiveIndex picks the item that marks the scroll position among items:
// the last message in view at the end of the timeline, else the first in
// view, else the last one above the viewport. It returns -1 when none fits.
func tocActiveIndex(items []tocItem, visFirst, visLast int, atEnd bool) int {
	firstIn, lastIn, above := -1, -1, -1
	for i, it := range items {
		switch {
		case it.EntryIdx < visFirst:
			above = i
		case it.EntryIdx <= visLast:
			if firstIn < 0 {
				firstIn = i
			}
			lastIn = i
		}
	}
	if atEnd && lastIn >= 0 {
		return lastIn
	}
	if firstIn >= 0 {
		return firstIn
	}
	return above
}

// selectTocRailItems caps the rail at tocMaxRailTicks evenly sampled items,
// always keeping the first, the last and the active one (index into items,
// or -1), as bb's selectTocRailItems does.
func selectTocRailItems(items []tocItem, active int) []tocItem {
	if len(items) <= tocMaxRailTicks {
		return items
	}
	maxIdx := len(items) - 1
	picked := make(map[int]bool, tocMaxRailTicks+1)
	for slot := 0; slot < tocMaxRailTicks; slot++ {
		picked[(slot*maxIdx*2+(tocMaxRailTicks-1))/(2*(tocMaxRailTicks-1))] = true
	}
	if active >= 0 && active <= maxIdx && !picked[active] {
		picked[active] = true
		// Drop the sampled neighbour nearest the active item to stay capped.
		drop, best := -1, maxIdx+1
		for idx := range picked {
			if idx == active || idx == 0 || idx == maxIdx {
				continue
			}
			d := idx - active
			if d < 0 {
				d = -d
			}
			if d < best || (d == best && idx < drop) {
				drop, best = idx, d
			}
		}
		if drop >= 0 {
			delete(picked, drop)
		}
	}
	out := make([]tocItem, 0, len(picked))
	for i := range items {
		if picked[i] {
			out = append(out, items[i])
		}
	}
	return out
}

func tocItemsByRole(items []tocItem, role tocRole) []tocItem {
	var out []tocItem
	for _, it := range items {
		if it.Role == role {
			out = append(out, it)
		}
	}
	return out
}

// tocPanelTab resolves which popover tab shows: the chosen one, else the
// active item's, else "Your messages". The agent tab needs agent messages.
func tocPanelTab(chosen string, items []tocItem, active int) tocRole {
	hasAgent := false
	for _, it := range items {
		if it.Role == tocRoleAgent {
			hasAgent = true
			break
		}
	}
	if !hasAgent {
		return tocRoleUser
	}
	switch chosen {
	case tocTabUser:
		return tocRoleUser
	case tocTabAgent:
		return tocRoleAgent
	}
	if active >= 0 && active < len(items) {
		return items[active].Role
	}
	return tocRoleUser
}

func tocTickName(it tocItem) string {
	who := "You"
	if it.Role == tocRoleAgent {
		who = "Agent"
	}
	label := it.Label
	if r := []rune(label); len(r) > 60 {
		label = string(r[:60]) + "…"
	}
	return who + ": " + label
}

// renderChatTOC renders the right-edge message rail and its hover popover.
func renderChatTOC(st *state.AppState, ts *chatViewState, threadID string, entriesFn func() []timelineEntry, paneWidthFn func() float32) {
	itemsFn := func() []tocItem {
		if st != nil {
			st.Track(state.DomainMessages)
		}
		return tocItemsFromEntries(entriesFn(), st.ActiveMessages[threadID])
	}
	visibleFn := func() bool {
		return tocRailVisible(itemsFn(), paneWidthFn())
	}
	ui.Watch(visibleFn, func(vis, _ bool) {
		if !vis {
			ts.TocOpen.Set(false)
			ts.TocTab.Set(tocTabAuto)
			ts.TocScrolledTo = ""
		}
	})

	ui.Show(visibleFn, func() {
		c := ui.Current()
		pFn := func() theme.Palette {
			if st != nil {
				st.Track(state.DomainTheme)
			}
			return threadPaletteCtx(c, st)
		}
		activeFn := func() int {
			items := itemsFn()
			var visFirst, visLast int
			atEnd := false
			if ts.Scroll != nil {
				ts.Scroll.Y()
			}
			if list := ts.ListEl.Get(); list != nil {
				visFirst, visLast = list.Visible()
				atEnd = list.AtEnd()
			}
			return tocActiveIndex(items, visFirst, visLast, atEnd)
		}
		jump := func(it tocItem) {
			ts.FollowEnd.Set(false)
			if list := ts.ListEl.Peek(); list != nil {
				list.ScrollTo(it.EntryIdx, s.Start)
			}
		}

		railHover := ui.NewSignal(false)
		panelHover := ui.NewSignal(false)
		updateTocHover := func() {
			if railHover.Peek() || panelHover.Peek() {
				ts.TocOpen.Set(true)
				return
			}
			// Defer closing until after sibling OnHover events in the same
			// pointer move settle so moving from rail onto panel stays open.
			c.Post(func() {
				if !railHover.Peek() && !panelHover.Peek() {
					ts.TocOpen.Set(false)
					ts.TocTab.Set(tocTabAuto)
					ts.TocScrolledTo = ""
				}
			})
		}
		ui.Watch(ts.TocOpen.Get, func(open, _ bool) {
			if !open {
				ts.TocTab.Set(tocTabAuto)
				ts.TocScrolledTo = ""
			}
		})

		rail := ui.Column().Key("chat-toc-" + threadID)
		size := rail.Size()
		rail.
			Style(s.Width(tocRailWidth), s.Height(s.Fill), s.Padding(theme.Space12, 0), s.Justify(s.Center), s.Align(s.Center), s.NoShrink(true)).
			Children(func() {
				stack := ui.Column().Key("chat-toc-rail-"+threadID).
					Style(s.Width(tocRailWidth), s.Align(s.Center)).
					Label("Thread table of contents").
					OnHover(func(in bool) {
						railHover.Set(in)
						updateTocHover()
					})

				items := ui.NewMemoFunc(func() []tocItem { return selectTocRailItems(itemsFn(), activeFn()) }, slices.Equal)
				activeID := ui.NewMemo(func() string {
					all, i := itemsFn(), activeFn()
					if i < 0 || i >= len(all) {
						return ""
					}
					return all[i].MessageID
				})
				hovered := ui.NewSignal("")
				height := func() float32 {
					return min(36, max(3, (size.Get().Height-theme.Space24)/float32(max(1, len(items.Get())))))
				}
				ui.Effect(func() { items.Get(); activeID.Get(); hovered.Get(); pFn(); stack.Repaint() })
				stack.Draw(func(p *ui.Painter, r ui.Rect) {
					drawMessageWave(p, r, items.Peek(), hovered.Peek(), activeID.Peek(), ui.Untrack(theme.Current))
				})
				stack.Children(func() {
					ui.For(items.Get, func(it tocItem) string { return it.MessageID }, func(it tocItem) {

						// ui.For retains matching IDs when history is prepended.
						current := func() tocItem {
							for _, entry := range items.Get() {
								if entry.MessageID == it.MessageID {
									return entry
								}
							}
							return it
						}
						slot := ui.ButtonBase().Key("chat-toc-tick-"+threadID+"-"+it.MessageID).
							Style(s.Width(tocRailWidth), s.Height(height), s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer)).
							Label(func() string { return tocTickName(current()) }).
							OnHover(func(in bool) {
								if in {
									hovered.Set(it.MessageID)
								} else if hovered.Peek() == it.MessageID {
									hovered.Set("")
								}
							})
						slot.OnClick(func() {
							ts.TocOpen.Set(true)
							jump(ui.Untrack(current))
						})

					})
				})

				ui.PopoverBase(stack, ts.TocOpen, func(panel ui.Element) {
					panel.Key("chat-toc-pop-"+threadID).
						Style(s.Width(tocPanelWidth), s.Padding(0, 4, 0, 0)).
						OnHover(func(in bool) {
							panelHover.Set(in)
							updateTocHover()
						})
					renderTOCPanel(st, ts, threadID, itemsFn, activeFn, pFn, jump, func() string {
						for _, it := range items.Get() {
							if it.MessageID == hovered.Get() {
								return tocTickName(it)
							}
						}
						return "Jump to message"
					})
				}, ui.Placement{Side: ui.SideLeft, Align: s.Start})
			})
	})
}

func renderTOCPanel(
	st *state.AppState,
	ts *chatViewState,
	threadID string,
	itemsFn func() []tocItem,
	activeFn func() int,
	pFn func() theme.Palette,
	jump func(tocItem), preview func() string,
) {
	panelTabFn := func() tocRole {
		return tocPanelTab(ts.TocTab.Get(), itemsFn(), activeFn())
	}
	shownFn := func() []tocItem {
		return tocItemsByRole(itemsFn(), panelTabFn())
	}
	activeRowIDFn := func() string {
		items := itemsFn()
		active := activeFn()
		tab := panelTabFn()
		shown := shownFn()
		if active < 0 || active >= len(items) {
			return ""
		}
		if items[active].Role == tab {
			return items[active].MessageID
		}
		// Highlight the nearest message of the shown role at or above the scroll position.
		activeID := ""
		for _, it := range shown {
			if it.EntryIdx <= items[active].EntryIdx {
				activeID = it.MessageID
			}
		}
		return activeID
	}
	hasAgentFn := func() bool {
		items := itemsFn()
		for _, it := range items {
			if it.Role == tocRoleAgent {
				return true
			}
		}
		return panelTabFn() == tocRoleAgent
	}

	card := ui.Column().Key("chat-toc-card-"+threadID).
		Style(s.Width(s.Fill), s.Padding(theme.Space4))
	theme.PopoverSurface(card, ui.Untrack(pFn)).Style(theme.Enter(theme.EnterPop))
	card.Children(func() {
		theme.SmallStrong.Apply(ui.Text(preview)).Style(s.TextColor(func() s.Color { return pFn().Text }), s.Padding(theme.Space8), s.SingleLine(true), s.Width(s.Fill))

		ui.Row().Style(
			s.Width(s.Fill),
			s.Gap(theme.Space2),
			s.Padding(theme.Space2, theme.Space2, theme.Space4, theme.Space2),
			s.Radius(theme.ControlRadius),
			s.Background(func() s.Color { return pFn().Hover }),
		).Children(func() {
			tabButton := func(key, label string, role tocRole, value string) {
				onFn := func() bool { return panelTabFn() == role }
				hovered := ui.NewSignal(false)
				b := ui.ButtonBase().Key("chat-toc-tab-"+key+"-"+threadID).
					Style(
						s.Grow(1),
						s.Basis(0),
						s.Height(theme.SizeCompact.Height()),
						s.Radius(theme.ControlRadius-theme.Space2),
						s.Align(s.Center),
						s.Justify(s.Center),
						s.Cursor(s.CursorPointer),
						s.Dynamic(func() s.Attr {
							if onFn() {
								p := pFn()
								return s.Of(s.Background(p.Thumb), s.BorderWidth(theme.HairlineWidth), s.BorderColor(p.Hairline))
							}
							return s.Attr{}
						}),
						theme.HoverFade,
					).
					Label(label).
					Role(ui.RoleTab).
					AccessSelected(onFn).
					OnHover(hovered.Set)
				fgFn := func() s.Color {
					p := pFn()
					if onFn() {
						return p.Text
					}
					if hovered.Get() {
						return p.TextSecondary
					}
					return p.TextMuted
				}
				b.OnClick(func() {
					ts.TocTab.Set(value)
					ts.TocScrolledTo = ""
				})
				b.Children(func() {
					theme.SmallStrong.Apply(ui.Text(label)).
						Style(s.TextColor(fgFn), s.SingleLine(true))
				})
			}
			ui.Show(hasAgentFn, func() {
				tabButton("agent", "Agent messages", tocRoleAgent, tocTabAgent)
			})
			tabButton("user", "Your messages", tocRoleUser, tocTabUser)
		})

		ui.ScrollView().Key("chat-toc-list-"+threadID).
			Style(s.Width(s.Fill), s.MaxHeight(tocPanelListMax)).
			Children(func() {
				ui.Column().Style(s.Width(s.Fill)).Children(func() {
					ui.Show(ts.HistoryHasMore.Get, func() {
						labelFn := func() string {
							if ts.OlderLoading.Get() {
								return "Loading earlier messages…"
							}
							return "Load earlier messages"
						}
						more := ui.ButtonBase().Key("chat-toc-more-"+threadID).
							Style(
								s.Width(s.Fill),
								s.Padding(theme.Space6, theme.Space8),
								s.Radius(theme.RowRadius),
								s.Cursor(s.CursorPointer),
								s.Dynamic(func() s.Attr {
									return s.Hover(s.Background(pFn().Hover))
								}),
							).
							Label(labelFn)
						more.OnClick(func() { loadOlderThreadHistory(st, ts, threadID) })
						more.Children(func() {
							theme.Small.Apply(ui.Text(labelFn)).
								Style(s.TextColor(func() s.Color { return pFn().TextLink }), s.SingleLine(true))
						})
					})

					ui.For(shownFn, func(it tocItem) string { return it.MessageID }, func(it tocItem) {
						onFn := func() bool { return it.MessageID == activeRowIDFn() }
						row := ui.ButtonBase().Key("chat-toc-item-"+threadID+"-"+it.MessageID).
							Style(
								s.Width(s.Fill),
								s.Padding(theme.Space6, theme.Space8),
								s.Radius(theme.RowRadius),
								s.Cursor(s.CursorPointer),
								s.Dynamic(func() s.Attr {
									p := pFn()
									if onFn() {
										return s.Background(p.Active)
									}
									return s.Hover(s.Background(p.Hover))
								}),
							).
							Label(it.Label).
							Role(ui.RoleOption).
							AccessSelected(onFn)
						ui.Effect(func() {
							if onFn() && ts.TocScrolledTo != it.MessageID {
								ts.TocScrolledTo = it.MessageID
								row.ScrollIntoView(ui.ScrollIntoViewOptions{})
							}
						})
						row.OnClick(func() { jump(it) })
						row.Children(func() {
							theme.Small.Apply(ui.Text(it.Label)).
								Style(
									s.TextColor(func() s.Color {
										p := pFn()
										if onFn() {
											return p.Text
										}
										return p.TextSecondary
									}),
									s.LineHeight(1.35),
									s.MaxLines(2),
									s.Width(s.Fill),
								)
						})
					})
				})
			})
	})
}

// loadOlderThreadHistory fetches the page of messages before the oldest
// loaded one and merges it into the thread.
func loadOlderThreadHistory(st *state.AppState, ts *chatViewState, threadID string) {
	msgs := st.ActiveMessages[threadID]
	if ts.OlderLoading.Peek() || !ts.HistoryHasMore.Peek() || len(msgs) == 0 || st.Backend == nil {
		return
	}
	ts.OlderLoading.Set(true)
	beforeID := msgs[0].ID
	var loaded protocol.MessageListResult
	runBackend(st, func(ctx context.Context) error {
		res, err := st.Backend.ListMessages(ctx, protocol.MessageListParams{
			ThreadID: threadID,
			BeforeID: beforeID,
			Limit:    tocHistoryPage,
		})
		loaded = res
		return err
	}, func(err error) {
		ts.OlderLoading.Set(false)
		if err != nil {
			return
		}
		ts.HistoryHasMore.Set(loaded.HasMore)
		st.MergeOlderMessages(threadID, loaded.Messages)
	})
}

// tocWaveAlpha is a message's opacity in the rail: full when hovered,
// raised for the message in view, faint otherwise.
func tocWaveAlpha(id, hovered, active string) float32 {
	switch id {
	case hovered:
		return 1
	case active:
		return .78
	}
	return .29
}

// Each message contributes a soft envelope to the same grid. The hovered
// and current messages change opacity only inside their hit areas, even
// across a peak.
func drawMessageWave(p *ui.Painter, r ui.Rect, items []tocItem, hovered, active string, pal theme.Palette) {
	if len(items) == 0 || r.H <= 0 {
		return
	}
	slot := float64(r.H) / float64(len(items))
	rows := max(1, int(math.Round(slot/3)))
	for i, item := range items {
		start, end := pal.Accent, pal.Red
		if item.Role == tocRoleUser {
			start, end = pal.Green, pal.Blue
		}
		alpha := tocWaveAlpha(item.MessageID, hovered, active)
		for y := range rows {
			t := (float64(y) + .5) / float64(rows)
			position := float64(i) + t
			radius := 0.0
			for j := max(0, i-1); j <= min(i+1, len(items)-1); j++ {
				n := float64(len(items[j].Label))
				d := (position - float64(j) - .5 - .12*math.Sin(n)) / (.28 + .06*math.Cos(7*float64(j)+2*n))
				radius += (.45 + .55*min(1, n/95)) * math.Exp(-.5*d*d)
			}
			radius *= 3 * (.89 + .19*math.Sin(position*slot*.24) + .16*math.Cos(position*slot*.41))
			ink := start.Mix(end, float32(t)).Mix(pal.Text, .23)
			for x := -3; x <= 3; x++ {
				k := float32(min(1, max(0, radius+1-math.Abs(float64(x)))))
				size := 1.25 + .89*k
				p.Fill(ui.Rect{X: r.X + r.W/2 + float32(x)*3 - size/2, Y: r.Y + float32(position*slot) - size/2, W: size, H: size}, ink.Alpha(alpha*(.1+.9*k)), size/2)
			}
		}
	}
}
