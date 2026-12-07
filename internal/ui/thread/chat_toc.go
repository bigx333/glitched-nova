package thread

import (
	"context"
	"fmt"
	"strings"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// Chat table of contents: a compact right-edge rail of message ticks with a
// hover popover listing message previews, modelled on bb's
// ThreadTableOfContents.
const (
	tocMinUserMessages = 3
	tocMaxRailTicks    = 20
	// tocMinPaneWidth hides the rail when the chat pane can't fit it beside
	// the reading column without crowding it.
	tocMinPaneWidth float32 = 600

	tocRailWidth       float32 = 28
	tocTickHeight      float32 = 3
	tocTickSlot        float32 = 11 // tick plus an 8pt gap; the whole slot is the click target
	tocTickWidth       float32 = 12
	tocActiveTickWidth float32 = 20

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
	text := m.Text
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
func renderChatTOC(st *state.AppState, ts *chatViewState, threadID string, entries []timelineEntry, paneWidth float32) {
	c := ui.Current()
	items := tocItemsFromEntries(entries, st.ActiveMessages[threadID])
	if !tocRailVisible(items, paneWidth) {
		ts.TocOpen, ts.TocTab, ts.TocScrolledTo = false, tocTabAuto, ""
		return
	}
	p := theme.Current()

	visFirst, visLast := ts.ListState.Visible()
	atEnd := ts.ListState.AtEnd()
	active := tocActiveIndex(items, visFirst, visLast, atEnd)
	activeID := ""
	if active >= 0 {
		activeID = items[active].MessageID
	}
	jump := func(it tocItem) {
		ts.ListState.FollowEnd = false
		ts.ListState.ScrollTo(it.EntryIdx, s.Start)
	}

	ui.Column().Key("chat-toc-"+threadID).
		Style(s.Width(tocRailWidth), s.Height(s.Fill), s.Padding(12, 0), s.Align(s.Center), s.NoShrink(true)).
		Children(func() {
			stack := ui.Column().Key("chat-toc-rail-"+threadID).
				Style(s.Width(tocRailWidth), s.Align(s.Center)).
				Label("Thread table of contents")
			stack.Children(func() {
				hot := ts.TocOpen
				// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				for _, it := range selectTocRailItems(items, active) {
					it := it
					isActive := it.MessageID == activeID
					w, col := tocTickWidth, p.TextFaint.Alpha(0.55)
					if hot {
						col = p.TextFaint
					}
					if isActive {
						w, col = tocActiveTickWidth, p.Accent
					}
					name := tocTickName(it)
					slot := ui.ButtonBase().Key("chat-toc-tick-"+threadID+"-"+it.MessageID).
						Style(s.Width(tocRailWidth), s.Height(tocTickSlot), s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer)).
						Label(name)
					// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
					if slot.Hovered() && !isActive {
						col = p.TextMuted
					}
					slot.OnClick(func() {
						ts.TocOpen = true
						jump(it)
					})
					slot.Children(func() {
						// TODO(mygo 1.0): .Background(col) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
						ui.Box().Size(w, tocTickHeight).Style(s.Radius(tocTickHeight/2), s.Background(col)).PassThrough(true)
					})
				}
			})

			// Open while the pointer is over the rail or the panel. The close is
			// decided after the panel builds so moving from the rail onto the
			// panel keeps it open.
			// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
			railHover := stack.Hovered()
			if railHover {
				ts.TocOpen = true
			}
			panelHover := false
			// TODO(mygo 1.0): ui.PopoverBase takes a signal in 1.0, not a pointer: keep ts.TocOpen in a *ui.Signal and pass it
			pop := ui.PopoverBase(stack, &ts.TocOpen, func(panel ui.Element) {
				panel.AttachTo(stack, s.AnchorTopLeft, s.AnchorTopRight).
					Width(tocPanelWidth).
					Padding(0, 4, 0, 0)
				panelHover = panel.Hovered()
				renderTOCPanel(st, ts, threadID, items, active, p, jump)
			}).Key("chat-toc-pop-" + threadID)

			if ts.TocOpen && !railHover && !panelHover {
				ts.TocOpen = false
				// TODO(mygo 1.0): c.Invalidate is gone: change a signal, and what reads it updates (from a goroutine, in c.Post)
				c.Invalidate()
			}
			if pop.Dismissed() || !ts.TocOpen {
				ts.TocTab, ts.TocScrolledTo = tocTabAuto, ""
			}
		})
}

func renderTOCPanel(st *state.AppState, ts *chatViewState, threadID string, items []tocItem, active int, p theme.Palette, jump func(tocItem)) {
	tab := tocPanelTab(ts.TocTab, items, active)
	shown := tocItemsByRole(items, tab)
	activeID := ""
	if active >= 0 {
		activeID = items[active].MessageID
		if items[active].Role != tab {
			// Highlight the nearest message of the shown role at or above
			// the scroll position.
			activeID = ""
			for _, it := range shown {
				if it.EntryIdx <= items[active].EntryIdx {
					activeID = it.MessageID
				}
			}
		}
	}
	hasAgent := len(shown) < len(items) || tab == tocRoleAgent

	card := ui.Column().Key("chat-toc-card-"+threadID).
		Style(s.Width(s.Fill), s.Padding(theme.Space4))
	theme.PopoverSurface(card, p).Transition(theme.Enter(theme.EnterPop))
	card.Children(func() {
		// TODO(mygo 1.0): .Background(p.Hover) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		ui.Row().Style(s.Width(s.Fill), s.Gap(theme.Space2), s.Padding(theme.Space2, theme.Space2, theme.Space4, theme.Space2), s.Radius(theme.ControlRadius), s.Background(p.Hover)).Children(func() {
			tabButton := func(key, label string, role tocRole, value string) {
				on := tab == role
				// TODO(mygo 1.0): .Height(theme.SizeCompact.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
				b := ui.ButtonBase().Key("chat-toc-tab-"+key+"-"+threadID).
					Style(s.Grow(1), s.Basis(0), s.Height(theme.SizeCompact.Height()), s.Radius(theme.ControlRadius-theme.Space2), s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer)).
					Transition(theme.HoverFade).
					Label(label).
					Role(ui.RoleTab).
					AccessSelected(on)
				fg := p.TextMuted
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if on {
					// TODO(mygo 1.0): .Border is an attribute now: put s.Border(…) in the element's Style, given a signal or a function of the state
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
					b.Background(p.Thumb).Border(theme.HairlineWidth, p.Hairline)
					fg = p.Text
				} else if b.Hovered() {
					fg = p.TextSecondary
				}
				b.OnClick(func() {
					ts.TocTab = value
					ts.TocScrolledTo = ""
				})
				b.Children(func() {
					theme.Label(theme.SmallStrong, label, fg).SingleLine()
				})
			}
			if hasAgent {
				tabButton("agent", "Agent messages", tocRoleAgent, tocTabAgent)
			}
			tabButton("user", "Your messages", tocRoleUser, tocTabUser)
		})

		ui.ScrollView().Key("chat-toc-list-"+threadID).
			Style(s.Width(s.Fill), s.MaxHeight(tocPanelListMax)).
			Children(func() {
				ui.Column().Style(s.Width(s.Fill)).Children(func() {
					// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					if ts.HistoryHasMore {
						label := "Load earlier messages"
						if ts.OlderLoading {
							label = "Loading earlier messages…"
						}
						more := ui.ButtonBase().Key("chat-toc-more-"+threadID).
							Style(s.Width(s.Fill), s.Padding(theme.Space6, theme.Space8), s.Radius(theme.RowRadius), s.Cursor(s.CursorPointer)).
							Label(label)
						// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
						if more.Hovered() {
							// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
							more.Background(p.Hover)
						}
						more.OnClick(func() { loadOlderThreadHistory(st, ts, threadID) })
						more.Children(func() {
							theme.Label(theme.Small, label, p.TextLink).SingleLine()
						})
					}
					// TODO(mygo 1.0): this loop runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
					for _, it := range shown {
						it := it
						on := it.MessageID == activeID
						row := ui.ButtonBase().Key("chat-toc-item-"+threadID+"-"+it.MessageID).
							Style(s.Width(s.Fill), s.Padding(theme.Space6, theme.Space8), s.Radius(theme.RowRadius), s.Cursor(s.CursorPointer)).
							Label(it.Label).
							Role(ui.RoleOption).
							AccessSelected(on)
						fg := p.TextSecondary
						// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
						if on {
							// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
							row.Background(p.Active)
							fg = p.Text
						} else if row.Hovered() {
							// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
							row.Background(p.Hover)
						}
						if on && ts.TocScrolledTo != it.MessageID {
							ts.TocScrolledTo = it.MessageID
							// TODO(mygo 1.0): .ScrollIntoView takes ui.ScrollIntoViewOptions{Align: …} in 1.0 (zero: as little as shows it) and returns nothing
							row.ScrollIntoView()
						}
						row.OnClick(func() { jump(it) })
						row.Children(func() {
							theme.Label(theme.Small, it.Label, fg).LineHeight(1.35).MaxLines(2).FillWidth()
						})
					}
				})
			})
	})
}

// loadOlderThreadHistory fetches the page of messages before the oldest
// loaded one and merges it into the thread.
func loadOlderThreadHistory(st *state.AppState, ts *chatViewState, threadID string) {
	msgs := st.ActiveMessages[threadID]
	if ts.OlderLoading || !ts.HistoryHasMore || len(msgs) == 0 || st.Backend == nil {
		return
	}
	ts.OlderLoading = true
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
		ts.OlderLoading = false
		if err != nil {
			return
		}
		ts.HistoryHasMore = loaded.HasMore
		st.MergeOlderMessages(threadID, loaded.Messages)
	})
}
