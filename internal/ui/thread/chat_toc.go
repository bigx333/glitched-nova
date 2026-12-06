package thread

import (
	"context"
	"fmt"
	"strings"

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
func renderChatTOC(c *ui.Context, st *state.AppState, ts *chatViewState, threadID string, entries []timelineEntry, paneWidth float32) {
	items := tocItemsFromEntries(entries, st.ActiveMessages[threadID])
	if !tocRailVisible(items, paneWidth) {
		ts.TocOpen, ts.TocTab, ts.TocScrolledTo = false, tocTabAuto, ""
		return
	}
	p := theme.Current(c)

	visFirst, visLast := ts.ListState.Visible()
	atEnd := ts.ListState.AtEnd()
	active := tocActiveIndex(items, visFirst, visLast, atEnd)
	activeID := ""
	if active >= 0 {
		activeID = items[active].MessageID
	}
	jump := func(it tocItem) {
		ts.ListState.FollowEnd = false
		ts.ListState.ScrollTo(it.EntryIdx, ui.Start)
	}

	ui.Column(c.Key("chat-toc-"+threadID)).
		Width(tocRailWidth).
		FillHeight().
		Padding(12, 0).
		AlignItems(ui.Center).
		Shrink(0).
		Children(func() {
			stack := ui.Column(c.Key("chat-toc-rail-" + threadID)).
				Width(tocRailWidth).
				AlignItems(ui.Center).
				Label("Thread table of contents")
			stack.Children(func() {
				hot := ts.TocOpen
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
					slot := ui.ButtonBase(c.Key("chat-toc-tick-" + threadID + "-" + it.MessageID)).
						Width(tocRailWidth).
						Height(tocTickSlot).
						AlignItems(ui.Center).
						Justify(ui.Center).
						Cursor(ui.CursorPointer).
						Label(name)
					if slot.Hovered() && !isActive {
						col = p.TextMuted
					}
					slot.OnClick(func() {
						ts.TocOpen = true
						jump(it)
					})
					slot.Children(func() {
						ui.Box(c).Size(w, tocTickHeight).Radius(tocTickHeight / 2).Background(col).PassThrough()
					})
				}
			})

			// Open while the pointer is over the rail or the panel. The close is
			// decided after the panel builds so moving from the rail onto the
			// panel keeps it open.
			railHover := stack.Hovered()
			if railHover {
				ts.TocOpen = true
			}
			panelHover := false
			pop := ui.PopoverBase(c.Key("chat-toc-pop-"+threadID), stack, &ts.TocOpen, func(panel ui.Element) {
				panel.AttachTo(stack, ui.AnchorTopLeft, ui.AnchorTopRight).
					Width(tocPanelWidth).
					Padding(0, 4, 0, 0)
				panelHover = panel.Hovered()
				renderTOCPanel(c, st, ts, threadID, items, active, p, jump)
			})
			if ts.TocOpen && !railHover && !panelHover {
				ts.TocOpen = false
				c.Invalidate()
			}
			if pop.Dismissed() || !ts.TocOpen {
				ts.TocTab, ts.TocScrolledTo = tocTabAuto, ""
			}
		})
}

func renderTOCPanel(c *ui.Context, st *state.AppState, ts *chatViewState, threadID string, items []tocItem, active int, p theme.Palette, jump func(tocItem)) {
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

	card := ui.Column(c.Key("chat-toc-card-" + threadID)).
		FillWidth().
		Padding(theme.Space4)
	theme.PopoverSurface(card, p).Transition(theme.Enter(c, theme.EnterPop))
	card.Children(func() {
		ui.Row(c).FillWidth().Gap(theme.Space2).Padding(theme.Space2, theme.Space2, theme.Space4, theme.Space2).Radius(theme.ControlRadius).Background(p.Hover).Children(func() {
			tabButton := func(key, label string, role tocRole, value string) {
				on := tab == role
				b := ui.ButtonBase(c.Key("chat-toc-tab-" + key + "-" + threadID)).
					Grow(1).
					Basis(0).
					Height(theme.SizeCompact.Height()).
					Radius(theme.ControlRadius - theme.Space2).
					AlignItems(ui.Center).
					Justify(ui.Center).
					Cursor(ui.CursorPointer).
					Transition(theme.HoverFade).
					Label(label).
					Role(ui.RoleTab).
					AccessSelected(on)
				fg := p.TextMuted
				if on {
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
					theme.Label(c, theme.SmallStrong, label, fg).SingleLine()
				})
			}
			if hasAgent {
				tabButton("agent", "Agent messages", tocRoleAgent, tocTabAgent)
			}
			tabButton("user", "Your messages", tocRoleUser, tocTabUser)
		})

		ui.Scroll(c.Key("chat-toc-list-" + threadID)).
			FillWidth().
			MaxHeight(tocPanelListMax).
			Children(func() {
				ui.Column(c).FillWidth().Children(func() {
					if ts.HistoryHasMore {
						label := "Load earlier messages"
						if ts.OlderLoading {
							label = "Loading earlier messages…"
						}
						more := ui.ButtonBase(c.Key("chat-toc-more-"+threadID)).
							FillWidth().
							Padding(theme.Space6, theme.Space8).
							Radius(theme.RowRadius).
							Cursor(ui.CursorPointer).
							Label(label)
						if more.Hovered() {
							more.Background(p.Hover)
						}
						more.OnClick(func() { loadOlderThreadHistory(st, ts, threadID) })
						more.Children(func() {
							theme.Label(c, theme.Small, label, p.TextLink).SingleLine()
						})
					}
					for _, it := range shown {
						it := it
						on := it.MessageID == activeID
						row := ui.ButtonBase(c.Key("chat-toc-item-"+threadID+"-"+it.MessageID)).
							FillWidth().
							Padding(theme.Space6, theme.Space8).
							Radius(theme.RowRadius).
							Cursor(ui.CursorPointer).
							Label(it.Label).
							Role(ui.RoleOption).
							AccessSelected(on)
						fg := p.TextSecondary
						if on {
							row.Background(p.Active)
							fg = p.Text
						} else if row.Hovered() {
							row.Background(p.Hover)
						}
						if on && ts.TocScrolledTo != it.MessageID {
							ts.TocScrolledTo = it.MessageID
							row.ScrollIntoView()
						}
						row.OnClick(func() { jump(it) })
						row.Children(func() {
							theme.Label(c, theme.Small, it.Label, fg).LineHeight(1.35).MaxLines(2).FillWidth()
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
