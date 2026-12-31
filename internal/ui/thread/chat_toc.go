package thread

import (
	"slices"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// Chat table of contents: a compact right-edge rail of message ticks with a
// hover popover listing message previews, modelled on bb's
// ThreadTableOfContents.
const (
	tocMaxRailTicks = 20
	// tocMinPaneWidth hides the rail when the chat pane can't fit it beside
	// the reading column without crowding it.
	tocMinPaneWidth float32 = 600

	tocRailWidth       float32 = 28
	tocTickHeight      float32 = 3
	tocTickSlot        float32 = 11 // tick plus an 8pt gap; the whole slot is the click target
	tocTickWidth       float32 = 12
	tocActiveTickWidth float32 = 20

	tocPanelWidth   float32 = 292
	tocPanelListMax float32 = 256
)

// Popover tab selection stored in chatViewState.TocTab; empty follows the
// active item.
const (
	tocTabAuto  = ""
	tocTabUser  = "user"
	tocTabAgent = "agent"
)

// tocRailVisible reports whether the rail shows: at least three user
// messages, and a chat pane wide enough (0 means not laid out yet).
func tocRailVisible(items []ContentsItem, paneWidth float32) bool {
	if !HasContents(items) {
		return false
	}
	return paneWidth == 0 || paneWidth >= tocMinPaneWidth
}

// selectTocRailItems caps the rail at tocMaxRailTicks evenly sampled items,
// always keeping the first, the last and the active one (index into items,
// or -1), as bb's selectTocRailItems does.
func selectTocRailItems(items []ContentsItem, active int) []ContentsItem {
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
	out := make([]ContentsItem, 0, len(picked))
	for i := range items {
		if picked[i] {
			out = append(out, items[i])
		}
	}
	return out
}

// tocPanelTab resolves which popover tab shows: the chosen one, else the
// active item's, else "Your messages". The agent tab needs agent messages.
func tocPanelTab(chosen string, items []ContentsItem, active int) ContentsRole {
	hasAgent := false
	for _, it := range items {
		if it.Role == ContentsAgent {
			hasAgent = true
			break
		}
	}
	if !hasAgent {
		return ContentsUser
	}
	switch chosen {
	case tocTabUser:
		return ContentsUser
	case tocTabAgent:
		return ContentsAgent
	}
	if active >= 0 && active < len(items) {
		return items[active].Role
	}
	return ContentsUser
}

func tocTickName(it ContentsItem, label string) string {
	who := "You"
	if it.Role == ContentsAgent {
		who = "Agent"
	}
	if r := []rune(label); len(r) > 60 {
		label = string(r[:60]) + "…"
	}
	return who + ": " + label
}

// renderChatTOC renders the right-edge message rail and its hover popover.
func renderChatTOC(st *state.AppState, ts *chatViewState, threadID string, entriesFn func() []timelineEntry, paneWidthFn func() float32) {
	itemsMemo := ui.NewMemoFunc(func() []ContentsItem {
		if st != nil {
			st.TrackThreadRows(threadID)
		}
		return ChatContents(entriesFn(), st.ActiveMessages[threadID])
	}, slices.Equal)
	itemsFn := itemsMemo.Get
	visibleMemo := ui.NewMemo(func() bool {
		return tocRailVisible(itemsFn(), paneWidthFn())
	})
	visibleFn := visibleMemo.Get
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
		activeMemo := ui.NewMemo(func() int {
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
			return ActiveContents(items, visFirst, visLast, atEnd)
		})
		activeFn := activeMemo.Get
		activeIDMemo := ui.NewMemo(func() string {
			items := itemsFn()
			active := activeFn()
			if active >= 0 && active < len(items) {
				return items[active].MessageID
			}
			return ""
		})
		activeSel := ui.NewSelector(activeIDMemo)
		live := LiveContents(st, threadID)
		liveSel := ui.NewSelector(ui.NewMemo(func() string { return live.Get().MessageID }))
		labelOf := func(it ContentsItem) string {
			if liveSel.Is(it.MessageID) {
				return live.Get().Label
			}
			return it.Label
		}
		jump := func(it ContentsItem) {
			st.ClearPendingMessageJump(threadID)
			ts.FollowEnd.Set(false)
			if list := ts.ListEl.Peek(); list != nil {
				ts.Find.Place.Stay()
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

		ui.Column().Key("chat-toc-"+threadID).
			Style(s.Width(tocRailWidth), s.Height(s.Fill), s.Padding(12, 0), s.Align(s.Center), s.NoShrink(true)).
			Children(func() {
				stack := ui.Column().Key("chat-toc-rail-"+threadID).
					Style(s.Width(tocRailWidth), s.Align(s.Center)).
					Label("Thread table of contents").
					OnHover(func(in bool) {
						railHover.Set(in)
						updateTocHover()
					})

				railItemsMemo := ui.NewMemoFunc(func() []ContentsItem {
					return selectTocRailItems(itemsFn(), activeFn())
				}, slices.Equal)
				stack.Children(func() {
					ui.For(railItemsMemo.Get, func(it ContentsItem) string { return it.MessageID }, func(it ContentsItem) {
						isActiveFn := func() bool { return activeSel.Is(it.MessageID) }
						slotHover := ui.NewSignal(false)
						name := func() string { return tocTickName(it, labelOf(it)) }
						slot := ui.ButtonBase().Key("chat-toc-tick-"+threadID+"-"+it.MessageID).
							Style(s.Width(tocRailWidth), s.Height(tocTickSlot), s.Align(s.Center), s.Justify(s.Center), s.Cursor(s.CursorPointer)).
							Label(name).
							OnHover(slotHover.Set)
						slot.OnClick(func() {
							ts.TocOpen.Set(true)
							jump(it)
						})
						slot.Children(func() {
							ui.Box().
								Style(
									s.Width(func() float32 {
										if isActiveFn() {
											return tocActiveTickWidth
										}
										return tocTickWidth
									}),
									s.Height(tocTickHeight),
									s.Radius(tocTickHeight/2),
									s.Background(func() s.Color {
										p := pFn()
										if isActiveFn() {
											return p.Accent
										}
										if slotHover.Get() {
											return p.TextMuted
										}
										if ts.TocOpen.Get() {
											return p.TextFaint
										}
										return p.TextFaint.Alpha(0.55)
									}),
								).
								PassThrough(true)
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
					renderTOCPanel(st, ts, threadID, itemsFn, activeFn, pFn, labelOf, jump)
				}, ui.Placement{Side: ui.SideLeft, Align: s.Start})
			})
	})
}

func renderTOCPanel(
	st *state.AppState,
	ts *chatViewState,
	threadID string,
	itemsFn func() []ContentsItem,
	activeFn func() int,
	pFn func() theme.Palette,
	labelOf func(ContentsItem) string,
	jump func(ContentsItem),
) {
	panelTabMemo := ui.NewMemo(func() ContentsRole {
		return tocPanelTab(ts.TocTab.Get(), itemsFn(), activeFn())
	})
	panelTabFn := panelTabMemo.Get
	shownMemo := ui.NewMemoFunc(func() []ContentsItem {
		return ContentsByRole(itemsFn(), panelTabFn())
	}, slices.Equal)
	shownFn := shownMemo.Get
	activeRowIDMemo := ui.NewMemo(func() string {
		items := itemsFn()
		active := activeFn()
		tab := panelTabFn()
		return NearestContents(items, active, tab)
	})
	activeRowSel := ui.NewSelector(activeRowIDMemo)
	hasAgentMemo := ui.NewMemo(func() bool {
		items := itemsFn()
		for _, it := range items {
			if it.Role == ContentsAgent {
				return true
			}
		}
		return panelTabFn() == ContentsAgent
	})
	hasAgentFn := hasAgentMemo.Get

	card := ui.Column().Key("chat-toc-card-"+threadID).
		Style(s.Width(s.Fill), s.Padding(theme.Space4))
	theme.PopoverSurface(card, ui.Untrack(pFn)).Style(theme.Enter(theme.EnterPop))
	card.Children(func() {
		ui.Row().Style(
			s.Width(s.Fill),
			s.Gap(theme.Space2),
			s.Padding(theme.Space2, theme.Space2, theme.Space4, theme.Space2),
			s.Radius(theme.ControlRadius),
			s.Background(func() s.Color { return pFn().Hover }),
		).Children(func() {
			tabButton := func(key, label string, role ContentsRole, value string) {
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
				tabButton("agent", "Agent messages", ContentsAgent, tocTabAgent)
			})
			tabButton("user", "Your messages", ContentsUser, tocTabUser)
		})

		ui.ScrollView().Key("chat-toc-list-"+threadID).
			Style(s.Width(s.Fill), s.MaxHeight(tocPanelListMax)).
			Children(func() {
				ui.Column().Style(s.Width(s.Fill)).Children(func() {
					ui.Show(func() bool { return ts.hasMore(st, threadID) }, func() {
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
						more.OnClick(func() { loadOlderThreadHistory(st, ts, threadID, nil) })
						more.Children(func() {
							theme.Small.Apply(ui.Text(labelFn)).
								Style(s.TextColor(func() s.Color { return pFn().TextLink }), s.SingleLine(true))
						})
					})

					ui.For(shownFn, func(it ContentsItem) string { return it.MessageID }, func(it ContentsItem) {
						onFn := func() bool { return activeRowSel.Is(it.MessageID) }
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
							Label(func() string { return labelOf(it) }).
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
							theme.Small.Apply(ui.Text(func() string { return labelOf(it) })).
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

// hasMore reports whether the hub has earlier messages than the ones here.
func (ts *chatViewState) hasMore(st *state.AppState, threadID string) bool {
	st.TrackThreadMessages(threadID)
	return st.HasEarlierMessages(threadID)
}

// loadOlderThreadHistory fetches the page of messages before the oldest
// loaded one and merges it into the thread.
func loadOlderThreadHistory(st *state.AppState, ts *chatViewState, threadID string, done func(error)) {
	if ts.OlderLoading.Peek() || !st.HasEarlierMessages(threadID) {
		return
	}
	message := st.PendingMessageJumpFor(threadID)
	st.LoadOlderMessages(threadID, ts.OlderLoading.Set, func(_ *protocol.MessageListResult, err error) {
		if done != nil {
			if done(err); message == "" {
				return
			}
		}
		chat.OlderFailed(st, threadID, message, err)
	})
}
