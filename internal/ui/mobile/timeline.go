package mobile

import (
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/timeline"
	"glitched-nova/internal/ui/toolview"
	"glitched-nova/internal/visual"
)

const (
	rowReplyActions = "reply-actions"
	rowSetup        = "setup"
	rowThinking     = "thinking"
	rowBackground   = "background"
	rowNeedsYou     = "needs-you"
)

// chatRow is one row of the phone's chat: a message, work from the timeline
// the desktop shows too, or a call of an open group. Every call has a row of
// its own, so that the list holds the place of the one being read.
type chatRow struct {
	msgKey  string
	entry   timeline.Entry
	call    toolCall
	earlier *protocol.EarlierItems
}

type chatRows struct {
	all   []timeline.Entry // including closed turns, for Find
	keys  []string
	byKey map[string]chatRow
}

func (r *chatRows) add(key string, row chatRow) {
	if _, dup := r.byKey[key]; dup {
		return
	}
	r.keys = append(r.keys, key)
	r.byKey[key] = row
}

// rowOf returns the first row of a message, or -1.
func (r chatRows) rowOf(messageID string) int {
	return slices.IndexFunc(r.keys, func(k string) bool { return messageID != "" && r.byKey[k].msgKey == messageID })
}

func messageRowKey(messageID string) string { return "m-" + messageID }

// entryRowKey is the key of the row that shows a message, or a part of one. The
// first one has the same key whatever it shows, so that a message that ends in an
// error stays the same row.
func entryRowKey(messageID string, e timeline.Entry) string {
	if (e.Kind == timeline.KindAgentMessage || e.Kind == timeline.KindThinking) && !e.Part.First {
		return messageRowKey(messageID) + "/" + e.Key
	}
	return messageRowKey(messageID)
}

// buildChatRows returns the rows of a thread's chat, its groups of tool calls
// closed. It keeps opened, the calls of the open groups, as calls join a group
// or leave it to show as visuals.
func buildChatRows(st *state.AppState, opened map[string]bool, folds *chat.Folds, threadID string) chatRows {
	rows := chatRows{byKey: map[string]chatRow{}}
	add := rows.add
	th, _ := chatThread(st, threadID)
	msgs := st.MessagesFor(threadID)
	var left []protocol.TurnItem // the calls of an open group just before, which show as visuals now
	rows.all = timeline.Rows(st, threadID, th)
	for _, e := range folds.Shown(rows.all) {
		switch e.Kind {
		case timeline.KindActivityCluster:
			if len(left) > 0 || clusterOpen(opened, e.Items) {
				setClusterOpen(opened, left, false)
				setClusterOpen(opened, e.Items, true)
			}
			left = nil
		case timeline.KindVisual, timeline.KindImageGallery, timeline.KindVisualError:
			if clusterOpen(opened, e.Items) {
				left = append(left, e.Items...)
			}
		default:
			left = nil
		}
		switch e.Kind {
		case timeline.KindUserMessage, timeline.KindCaptainBootstrap, timeline.KindAgentMessage, timeline.KindThinking, timeline.KindSummaryCard, timeline.KindErrorRow:
			key := msgs[e.MessageIdx].ID
			if key == "" {
				key = fmt.Sprintf("msg-%d", e.MessageIdx)
			}
			add(entryRowKey(key, e), chatRow{msgKey: key, entry: e})
		case timeline.KindVisual:
			// A widget and a page may have the same ID.
			add(e.Key+"-"+string(e.Visual.VisualKind), chatRow{entry: e})
		case timeline.KindActivityCluster:
			row := chatRow{entry: e}
			if len(e.Items) == 0 && len(e.Earlier) > 0 { // They go to several places, when they are here.
				row.earlier = &e.Earlier[0]
			}
			add(e.Key, row)
		case timeline.KindNotificationCard, timeline.KindImageGallery, timeline.KindVisualError, timeline.KindDiffCard, timeline.KindPlan, timeline.KindAnswers, timeline.KindTurn:
			add(e.Key, chatRow{entry: e})
		case timeline.KindWaitingMarker:
			if len(e.Items) > 0 { // a subagent
				add(e.Key, chatRow{entry: e})
			} else {
				add(rowThinking+e.Title, chatRow{entry: e})
			}
		case timeline.KindBackgroundMarker:
			add(rowBackground, chatRow{})
		case timeline.KindNeedsYouMarker:
			add(rowNeedsYou, chatRow{})
		case timeline.KindReplyActions: // of a reply that isn't loaded
			add(rowReplyActions, chatRow{})
		case timeline.KindSetupProgress:
			add(rowSetup, chatRow{})
		}
	}
	return rows
}

// withOpenCalls returns rows with those of the calls of the open groups.
func (r chatRows) withOpenCalls(opened map[string]bool, names toolview.Names) chatRows {
	out := chatRows{keys: make([]string, 0, len(r.keys)), byKey: make(map[string]chatRow, len(r.keys))}
	for _, k := range r.keys {
		row := r.byKey[k]
		out.add(k, row)
		if row.entry.Kind != timeline.KindActivityCluster || row.earlier != nil || !clusterOpen(opened, row.entry.Items) {
			continue
		}
		items := toolview.MergeTodos(row.entry.Items)
		before := chat.StepsBefore(row.entry.Items, items, row.entry.Earlier)
		for i, it := range items {
			for _, gap := range before[it.ID] {
				out.add("load-"+gap.FirstID, chatRow{earlier: &gap})
			}
			call := newToolCall(it, names)
			call.last = i == len(items)-1
			out.add("call-"+nonEmpty(it.ID, fmt.Sprintf("%s-%d", k, i)), chatRow{call: call})
		}
	}
	return out
}

// callStateKey is the key of a tool call's group in Shell.ExpandedItems.
func callStateKey(it protocol.TurnItem) string {
	return "tool-group/" + it.ThreadID + "/" + nonEmpty(it.ID, it.Title)
}

func clusterOpen(opened map[string]bool, items []protocol.TurnItem) bool {
	return slices.ContainsFunc(items, func(it protocol.TurnItem) bool { return opened[callStateKey(it)] })
}

func setClusterOpen(opened map[string]bool, items []protocol.TurnItem, open bool) {
	for _, it := range items {
		if open {
			opened[callStateKey(it)] = true
		} else {
			delete(opened, callStateKey(it))
		}
	}
}

// holdChat keeps the chat where it is as something in it opens or closes, also
// at its end, which it follows otherwise. Call it before the change.
func (s *Shell) holdChat() {
	if s.chatHold != nil {
		s.chatHold()
	}
}

// renderChatTimeline is the conversation. It makes only the rows in view, opens
// at its end or where it was left scrolled up, and follows its end while it shows
// it (chat.Place). Elsewhere the row at the top
// stays where it is as rows above it change, as when earlier messages load near
// the start.
// renderChatTimeline returns the height that the other parts of the chat leave
// to the messages.
func renderChatTimeline(st *state.AppState, s *Shell, threadID string) (height func() float32) {
	s.ensureMaps()
	// Its own for every opening. Where the chat opens is up to its chat.Place.
	s.ChatScroll = s.screenScroll(st)
	folds := s.folds(threadID)
	built := ui.NewMemoFunc(func() chatRows {
		_ = st.Track(state.DomainThreads, state.DomainData)
		_ = st.TrackThreadRows(threadID)
		return buildChatRows(st, s.ExpandedItems, folds, threadID)
	}, nil)
	rows := ui.NewMemoFunc(func() chatRows {
		_ = s.track()
		return built.Get().withOpenCalls(s.ExpandedItems, panes.ToolNames(st, threadID))
	}, nil)
	keys := ui.NewMemoFunc(func() []string { return rows.Get().keys }, slices.Equal).Get
	shown := ui.NewSignal[*chat.JumpList](nil).OwnedWrite()

	renderChatFind(st, s, threadID, shown.Get, func() []timeline.Entry { return built.Get().all })
	ui.Show(func() bool { return len(keys()) > 0 }, func() { renderHistoryNotice(st, s, threadID) })
	area := ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).
		Children(func() { renderChatRows(st, s, threadID, rows, keys, shown.Get, shown.Set) })
	return func() float32 { return area.Size().Get().Height }
}

func renderChatRows(st *state.AppState, s *Shell, threadID string, rows *ui.Memo[chatRows], keys func() []string, shown func() *chat.JumpList, show func(*chat.JumpList)) {
	folds := s.folds(threadID)
	rowOf := func(messageID string) int { return rows.Get().rowOf(messageID) }
	chat.Jump{
		Thread:  threadID,
		History: func() *chat.History { return s.history(st, threadID) },
		Row:     rowOf,
		Unfold: func(messageID string) bool {
			th, _ := chatThread(st, threadID)
			return folds.Unfold(timeline.Rows(st, threadID, th), st.MessagesFor(threadID), messageID)
		},
		List: shown,
	}.Watch(st)
	ui.Show(func() bool { return len(keys()) > 0 }, func() {
		ui.Box().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).Children(func() {
			listed := ui.NewMemoFunc(func() []string {
				all := keys()
				if len(all) > 0 && chat.HasRoom(st, threadID) {
					all = append(slices.Clip(all), chat.RoomKey)
				}
				return all
			}, slices.Equal).Get
			place := &chat.Place{Thread: threadID, Prompt: messageRowKey, Keys: listed, Bottom: ScreenMargin, Side: ScreenMargin,
				Gaps: ui.NewMemoFunc(func() []chat.StepGap {
					now := rows.Get()
					return chat.StepGaps(now.keys, func(k string) timeline.Entry { return now.byKey[k].entry }, st.MessagesFor(threadID))
				}, nil).Get,
			}
			s.find.Place = place
			drawRow := func(k string) {
				row := ui.Untrack(rows.Get).byKey[k]
				if row.earlier != nil {
					place.EarlierSteps(st, row.earlier.FirstID, k, false, HitMin)
					return
				}
				if row.call.title != "" {
					call := ui.NewMemo(func() toolCall { return rows.Get().byKey[k].call })
					ui.Dynamic(func() { renderToolCall(st, s, theme.Current(), threadID, k, call.Get()) })
					return
				}
				// The gap above a row is its own: the calls of a group have none.
				ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(ScreenMargin, 0, 0, 0)).Children(func() {
					if row.entry.Kind == timeline.KindWaitingMarker && len(row.entry.Items) == 0 {
						writes := chat.WritesText(st, threadID)
						ui.Row().Key("mobile-thinking").Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(24), mygostyle.Align(mygostyle.Center), mygostyle.Padding(2, 0)).Children(func() {
							ui.Show(func() bool { return !writes() }, func() { theme.WorkingSign(row.entry.Title, chat.RunTime(st, threadID), typeScale[Meta].Size) })
						})
						return
					}
					switch k {
					case rowReplyActions:
						renderMobileReplyActions(st, s, "m-reply-actions-"+threadID, threadID, func() []protocol.ReplyAction {
							return st.UnattachedReplyActionsFor(threadID)
						})
						return
					case rowSetup:
						ui.Dynamic(func() {
							_ = st.Track(state.DomainThreads, state.DomainData)
							if pl := st.PendingLaunch(threadID); pl != nil {
								renderMobileSetupProgressCard(st, s, theme.Current(), pl)
							}
						})
						return
					case rowNeedsYou:
						ui.Row().Key("mobile-needs-you").Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Padding(2, 0)).Children(func() {
							theme.WaitingSign(state.WaitingForTitle, typeScale[Meta].Size)
						})
						return
					case rowBackground:
						renderBackgroundRow(st, threadID, func() { st.StopThread(phoneRunCall(st), threadID) })
						return
					}
					if row.msgKey != "" {
						last := row.entry // stays if the row goes
						renderMessageItem(st, s, threadID, row.msgKey, func() timeline.Entry {
							if now, ok := rows.Get().byKey[k]; ok {
								last = now.entry
							}
							return last
						})
						return
					}
					entry := func() timeline.Entry { return rows.Get().byKey[k].entry }
					if row.entry.Kind == timeline.KindActivityCluster {
						renderActivityCluster(s, k, entry)
						return
					}
					if row.entry.Kind == timeline.KindTurn {
						renderTurnRow(s, folds, k, entry)
						return
					}
					same := ui.NewMemoFunc(entry, func(a, b timeline.Entry) bool { return reflect.DeepEqual(a, b) })
					ui.Dynamic(func() {
						_ = st.Track(state.DomainData)
						_ = s.track()
						renderWorkRow(st, s, theme.Current(), threadID, same.Get())
					})
				})
			}
			list := ui.List(listed, func(k string) string { return k }, func(k string, _ ui.ListRow) {
				place.Row(k, func() { drawRow(k) })
			}).
				FollowEnd()
			s.chatHold = list.HoldPlace
			folds.AtEnd = list.AtEnd
			if ui.Untrack(func() bool { _, _, asked := s.ChatScroll.Target(); return !asked && s.ChatScroll.Y() > 0 }) {
				// The place knows better where the chat was left: rows may
				// have come above that since.
				s.scroll = ui.NewScrollState()
				s.ChatScroll = s.scroll
			}
			list.Key("mobile-chat-scroll-"+threadID).
				TrackScroll(s.ChatScroll).
				Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill), mygostyle.Padding(place.Top, place.Side, place.Bottom, place.Side))
			chat.WatchPlace(st, place, list)
			earlier := renderEarlierMessages(st, threadID, list.Visible)
			view := &chatView{threadID: threadID, visible: list.Visible, atEnd: list.AtEnd, rowOf: rowOf, earlier: earlier}
			s.chatView = view
			show(&chat.JumpList{
				Show: func(row int) {
					place.Linked()
					list.HoldPlace()
					list.ScrollTo(row, mygostyle.Start)
				},
				Loading:  earlier.loading,
				Older:    earlier.load,
				OlderFor: earlier.page,
			})
			ui.OnCleanup(func() {
				show(nil)
				view.gone = true
				if s.chatView == view {
					folds.AtEnd = nil
				}
				if s.chatView == view {
					s.chatView = nil
				}
				// Another list of the same chat may have come first.
				if s.contents.view.Peek() == view {
					s.contents.open.Set(false)
					s.contents.view.Set(nil)
					s.contents.at = nil
				}
			})
			renderJumpToLatest(list.AtEnd, list.ScrollBy, func() {
				st.ClearPendingMessageJump(threadID)
				place.Stay()
				list.ScrollToEnd()
			})
		})
	}, func() {
		empty := ui.ScrollView().Key("mobile-chat-empty-" + threadID)
		if threadID == "" {
			empty.TrackScroll(s.ChatScroll) // back leads to the suggestion that was opened
		}
		empty.
			Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).
			Children(func() {
				ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(ScreenMargin)).Children(func() {
					ui.Show(func() bool {
						_ = st.Track(state.DomainThreads, state.DomainData, state.DomainConnection)
						_ = st.TrackThreadRows(threadID)
						return s.history(st, threadID).Loading()
					}, func() {
						ui.Column().Key("mobile-chat-loading").Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(12), mygostyle.Padding(48, 0)).Children(func() {
							theme.Spinner(IconTab, theme.Roles.TextMuted)
							Label(Body, "Loading messages…", mygostyle.Color{})
						})
					}, func() { renderNoMessages(st, s, threadID) })
				})
			})
	})
}

// renderJumpToLatest leads to the end of the chat while something else shows. A
// swipe that starts on it scrolls the chat below it.
func renderJumpToLatest(atEnd func() bool, scroll func(dy float32) bool, jump func()) {
	ui.Show(func() bool { return !atEnd() }, func() {
		ui.Row().Style(mygostyle.Position(mygostyle.Absolute), mygostyle.Bottom(8), mygostyle.Left(0), mygostyle.Right(0), mygostyle.Justify(mygostyle.Center)).PassThrough(true).
			// Here, as a swipe on the button itself would be the button's.
			OnScroll(func(ev ui.ScrollEvent) bool { return scroll(ev.DY) }).Children(func() {
			tappable("mobile-jump-latest", CompactHeight, func(face ui.Element, _ *ui.Signal[bool]) {
				theme.PopoverSurface(face, ui.Untrack(theme.Current))
				face.Style(mygostyle.Padding(0, 14), mygostyle.Gap(6), mygostyle.Radius(theme.PillRadius)).Children(func() {
					theme.Icon("arrow.down", 13, mygostyle.Color{}).Style(mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextSecondary }))
					Label(MetaStrong, "Jump to latest", mygostyle.Color{}).Style(mygostyle.TextColor(func() mygostyle.Color { return theme.Current().Text }), mygostyle.SingleLine(true))
				})
			}).Label("Jump to latest").Style(theme.Enter(theme.EnterPop)).OnClick(func() {
				mygo.Haptics.Selection()
				jump()
			})
		})
	})
}

// earlierFrom is how many rows from the start of a chat its earlier messages
// load.
const earlierFrom = 3

// earlierMessages loads what came before the messages of a chat. failed is why
// that didn't work, or "".
type earlierMessages struct {
	loading func() bool
	failed  func() string
	load    func()
	// page is load for a search, which gets to know how it ended.
	page func(done func(error))
}

// renderEarlierMessages loads the earlier messages of a chat as the user nears
// its start, and says over its top that they load, or why they can't. It returns
// whether they load, and what loads them for a link to a message.
func renderEarlierMessages(st *state.AppState, threadID string, visible func() (first, last int)) earlierMessages {
	loading, failed, near := ui.NewSignal(false), ui.NewSignal(""), ui.NewSignal(false)
	source := 0 // counts changes of where messages come from
	page := func(done func(error)) {
		if loading.Peek() || !st.HasEarlierMessages(threadID) {
			return
		}
		failed.Set("")
		from, message := source, st.PendingMessageJumpFor(threadID)
		st.LoadOlderMessages(threadID, loading.Set, func(_ *protocol.MessageListResult, err error) {
			if err != nil && from == source {
				failed.Set(err.Error())
			}
			if done != nil {
				done(err)
			}
			if message != "" {
				chat.OlderFailed(st, threadID, message, err)
			}
		})
	}
	load := func() { page(nil) }
	ui.AfterFrame(func() {
		first, last := visible()
		near.Set(last > 0 && first <= earlierFrom)
		if near.Peek() && failed.Peek() == "" {
			load()
		}
	})
	// What failed may work once the hub or the thread's machine is back.
	type origin struct {
		conn   state.ConnectionStatus
		asleep bool
	}
	ui.Watch(func() origin {
		_ = st.Track(state.DomainConnection, state.DomainData)
		return origin{st.Connection, st.ThreadSandboxStatus(threadID).DeferReads}
	}, func(_, _ origin) {
		source++
		failed.Set("")
	})

	ui.Show(func() bool {
		_ = st.Track(state.DomainNav)
		jumps := st.PendingMessageJumpFor(threadID) != ""
		return near.Get() && failed.Get() != "" || (near.Get() || jumps) && loading.Get()
	}, func() {
		ui.Row().Style(mygostyle.Position(mygostyle.Absolute), mygostyle.Top(8), mygostyle.Width(mygostyle.Fill), mygostyle.Padding(0, ScreenMargin), mygostyle.Justify(mygostyle.Center)).PassThrough(true).Children(func() {
			card := theme.SurfaceRow(theme.Roles.Popover).Key("mobile-earlier-"+threadID).
				Style(mygostyle.MinHeight(HitMin), mygostyle.Padding(4, 14), mygostyle.Gap(10), mygostyle.Align(mygostyle.Center))
			theme.PopoverSurface(card, theme.Current()).Style(mygostyle.Radius(HitMin / 2))
			card.Children(func() {
				ui.DynamicOn(failed.Get, func(why string) {
					if why == "" {
						theme.Spinner(16, theme.Roles.TextSecondary)
						Label(Meta, "Loading earlier messages…", theme.Roles.TextSecondary)
						return
					}
					ui.Column().Style(mygostyle.Shrink(1), mygostyle.MinWidth(0)).Children(func() {
						Label(Meta, "Earlier messages couldn't be loaded", theme.Roles.Text)
						Label(Meta, why, theme.Roles.TextSecondary).Style(mygostyle.MaxLines(2))
					})
					Button("mobile-earlier-retry", ButtonSpec{Variant: ButtonGhost, Compact: true, Label: "Try again"}).OnClick(load)
				})
			})
		})
	})
	return earlierMessages{loading: loading.Get, failed: failed.Get, load: load, page: page}
}

// renderWorkRow draws the work that is not collapsed: cards and visuals.
func renderWorkRow(st *state.AppState, s *Shell, p theme.Palette, threadID string, e timeline.Entry) {
	if e.Kind == timeline.KindDiffCard {
		renderDiffCard(st, s, threadID, e)
		return
	}
	if len(e.Items) == 0 {
		return
	}
	key := nonEmpty(e.Items[0].ID, e.Key)
	switch e.Kind {
	case timeline.KindNotificationCard:
		renderMobileNotificationCard(st, s, p, key, e.Items[0])
	case timeline.KindPlan:
		renderPlanCard(st, s, threadID, key, key)
	case timeline.KindAnswers:
		renderAnswersCard(key, e.Items[0])
	case timeline.KindVisualError:
		renderMobileVisualError(p, key, e.Visual.Title, e.Visual.ErrorText, nil)
	case timeline.KindImageGallery:
		renderMobileImageVisualGroup(st, s, p, key, e.Visuals)
	case timeline.KindVisual:
		if e.Visual.VisualKind == visual.KindHTML {
			renderMobileHTMLVisualCard(st, s, p, threadID, key, e.Visual)
		} else {
			renderMobileWidgetVisual(st, s, p, threadID, key, e.Visual)
		}
	case timeline.KindWaitingMarker:
		ui.Row().Key("m-wait-"+key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center)).Children(func() {
			theme.WorkingSign(e.Title, func() string { return e.Detail }, typeScale[Meta].Size)
		})
	}
}

// cardSlice draws el as a part of a card made of several rows: its top, its
// bottom, both or neither.
func cardSlice(el ui.Element, top, bottom func() bool) ui.Element {
	return el.Style(
		mygostyle.Width(mygostyle.Fill),
		mygostyle.Overflow(mygostyle.Clip),
		mygostyle.Background(func() mygostyle.Color { return theme.Current().Card }),
		mygostyle.BorderColor(func() mygostyle.Color { return theme.Current().Border }),
		mygostyle.Dynamic(func() mygostyle.Attr {
			var line, t, b, rt, rb float32
			if !theme.Current().Dark {
				line = theme.HairlineWidth
			}
			if top() {
				t, rt = line, RadiusGroup
			}
			if bottom() {
				b, rb = line, RadiusGroup
			}
			return mygostyle.Of(mygostyle.BorderWidth(t, line, b, line), mygostyle.Radius(rt, rt, rb, rb))
		}),
	)
}

// renderActivityCluster is a run of tool calls: one line, which a tap opens to
// a row for each call.
func renderActivityCluster(s *Shell, key string, entry func() timeline.Entry) {
	isOpen := func() bool {
		_ = s.track()
		return clusterOpen(s.ExpandedItems, entry().Items)
	}
	statsFn := ui.NewMemo(func() timeline.ClusterStats { e := entry(); return timeline.Stats(e.Items, e.Earlier...) }).Get

	card := ui.Column().Key("m-" + key)
	cardSlice(card, func() bool { return true }, func() bool { return !isOpen() }).Children(func() {
		head := ui.Row().Key("m-hdr-"+key).
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(HitMin), mygostyle.Padding(6, ScreenMargin), mygostyle.Gap(rowGap), mygostyle.Align(mygostyle.Center)).
			Role(ui.RoleButton).
			Label(func() string { return statsFn().Label() }).
			Expanded(isOpen).
			OnClick(func() {
				mygo.Haptics.Selection()
				s.holdChat()
				items := entry().Items
				setClusterOpen(s.ExpandedItems, items, !clusterOpen(s.ExpandedItems, items))
				s.touch()
			})
		PressFill(head, theme.Palette{}).Children(func() {
			ui.Dynamic(func() {
				stats, p := statsFn(), theme.Current()
				ink := p.TextSecondary
				switch {
				case stats.Failed > 0:
					ink = p.DangerInk
				case stats.Running > 0:
					ink = p.AccentInk
				}
				switch {
				case stats.Running > 0:
					StatusGlyph(StatusRunning)
				case stats.Failed > 0:
					failedGlyph(p)
				case stats.Stopped > 0:
					StatusGlyph(StatusIdle)
				default:
					StatusGlyph(StatusSettled)
				}
				// What failed stays to be seen where the line is too long.
				Label(MetaStrong, stats.Short, ink).Style(mygostyle.MaxLines(2), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
				if how := stats.How(); how != "" {
					theme.Tabular(Label(MetaStrong, how, ink)).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
				}
			})
			ui.DynamicOn(isOpen, func(open bool) {
				chev := "chevron.right"
				if open {
					chev = "chevron.down"
				}
				theme.Icon(chev, 12, mygostyle.Color{}).Style(mygostyle.NoShrink(true), mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextFaint }))
			})
		})
	})
}

// renderTurnRow stands for what a finished turn did, which a tap opens.
func renderTurnRow(s *Shell, folds *chat.Folds, key string, entry func() timeline.Entry) {
	isOpen := func() bool { return folds.Open(key) }
	what := func() string {
		_, short := timeline.TurnWork(entry())
		return short
	}
	head := cardSlice(ui.Row().Key("m-"+key), func() bool { return true }, func() bool { return true }).
		Style(mygostyle.MinHeight(HitMin), mygostyle.Padding(6, ScreenMargin), mygostyle.Gap(rowGap), mygostyle.Align(mygostyle.Center)).
		Role(ui.RoleButton).
		Label(func() string {
			if w := what(); w != "" {
				return entry().Title + " · " + w
			}
			return entry().Title
		}).
		Expanded(isOpen).
		OnClick(func() {
			mygo.Haptics.Selection()
			s.holdChat()
			folds.Set(key, !ui.Untrack(isOpen))
		})
	PressFill(head, theme.Palette{}).Children(func() {
		ui.Row().Style(mygostyle.Width(IconRow), mygostyle.Justify(mygostyle.Center), mygostyle.NoShrink(true)).Children(func() {
			theme.Icon("clock", 13, theme.Roles.TextMuted)
		})
		ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0)).Children(func() {
			theme.Tabular(LabelBind(MetaStrong, func() string { return entry().Title }, theme.Roles.TextSecondary))
			ui.Show(func() bool { return what() != "" }, func() { LabelBind(Meta, what, theme.Roles.TextMuted) })
		})
		ui.DynamicOn(isOpen, func(open bool) {
			chev := "chevron.right"
			if open {
				chev = "chevron.down"
			}
			theme.Icon(chev, 12, theme.Roles.TextFaint).Style(mygostyle.NoShrink(true))
		})
	})
}

// titleParts is a title that can be cut in the middle (chat.CutTitle).
type titleParts struct{ head, tail string }

func (t titleParts) render(label func(string) ui.Element) {
	chat.CutTitle(t.view(), label)
}

func (t titleParts) view() toolview.View { return toolview.View{Head: t.head, Tail: t.tail} }

// toolCall is what the phone's chat shows of a tool call.
type toolCall struct {
	id, title, detail, err string
	view                   titleParts
	failure, halted, took  string
	long                   bool // took is worth telling in the row
	phase                  protocol.TurnItemPhase
	last                   bool // in its group
	more                   bool // a tap shows it
}

func newToolCall(it protocol.TurnItem, names toolview.Names) toolCall {
	v := toolview.Of(it, "", names)
	call := toolCall{id: it.ID, title: v.Title, view: titleParts{v.Head, v.Tail}, err: it.Error, failure: timeline.ToolFailure(it), phase: it.Phase}
	if call.halted = timeline.Halted(it); call.halted != "" {
		call.phase = "" // Nothing failed.
		if call.err == protocol.ToolStopped {
			call.err = "" // The row says so.
		}
	}
	if it.DurationMs > 0 {
		call.took, call.long = timeline.FormatDuration(it.DurationMs), timeline.TookLong(it.DurationMs)
	}
	call.more = it.ID != "" && (it.Kind == protocol.TurnItemCommand || it.InputSummary != "" || it.Error != "" ||
		it.OutputPreview != "" || it.JournalLength > 0 || len(it.TouchedPaths) > 0)
	return call
}

// label names the button of a call.
func (c toolCall) label() string {
	parts := slices.DeleteFunc([]string{c.title, c.detail, c.failure, c.halted, c.took}, func(s string) bool { return s == "" })
	return strings.Join(parts, ", ")
}

// errorLines is how much of a call's error its row shows.
const errorLines = 3

// renderToolCall is one tool call of an open group: a status glyph, the title,
// how it failed and how long it took, the argument in mono on a second line, and
// why it failed. A tap shows all of it (toolSheet).
func renderToolCall(st *state.AppState, s *Shell, p theme.Palette, threadID, key string, call toolCall) {
	cardSlice(ui.Column().Key("m-"+key), func() bool { return false }, func() bool { return call.last }).Children(func() {
		theme.Divider().Style(mygostyle.Margin(0, 0, 0, ScreenMargin+IconRow+rowGap))
		row := ui.Row().
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(RowHeight), mygostyle.Padding(10, ScreenMargin), mygostyle.Gap(rowGap), mygostyle.Align(mygostyle.Center))
		if call.more {
			PressFill(row, theme.Palette{}).Key("m-more-" + key).Role(ui.RoleButton).Label(call.label()).OnClick(func() {
				mygo.Haptics.Selection()
				s.openToolCall(threadID, call.id)
			})
		}
		row.Children(func() {
			switch call.phase {
			case protocol.TurnPhaseRunning, protocol.TurnPhaseForming:
				StatusGlyph(StatusRunning)
			case protocol.TurnPhaseDone:
				StatusGlyph(StatusSettled)
			case protocol.TurnPhaseFailed:
				failedGlyph(p)
			default:
				StatusGlyph(StatusIdle)
			}
			ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Gap(2)).Children(func() {
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(8), mygostyle.Align(mygostyle.Center)).Children(func() {
					ui.Row().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0)).Children(func() {
						s.find.MarkTitle(call.id, call.view.view(), func(s string) ui.Element { return Label(MetaStrong, s, theme.Roles.Text) })
					})
					if call.failure != "" {
						Label(MetaStrong, call.failure, theme.Roles.DangerInk).Style(mygostyle.NoShrink(true))
					}
					if call.halted != "" {
						Label(Meta, call.halted, theme.Roles.TextMuted).Style(mygostyle.NoShrink(true))
					}
					if call.took != "" && call.long {
						theme.Tabular(Label(Meta, call.took, theme.Roles.TextMuted)).Style(mygostyle.NoShrink(true))
					}
				})
				if call.detail != "" {
					s.find.Mark(Label(Mono, call.detail, theme.Roles.TextMuted).Style(mygostyle.SingleLine(true)), call.id, chat.FindArgument)
				}
				if call.err != "" {
					ink := theme.Roles.DangerInk
					if call.halted != "" {
						ink = theme.Roles.TextSecondary
					}
					s.find.Mark(Label(Mono, call.err, ink).Style(mygostyle.MaxLines(errorLines)), call.id, chat.FindError)
				}
				renderFoundInCall(s, call.id, call.err)
			})
		})
	})
}

func failedGlyph(p theme.Palette) {
	ui.Row().Style(mygostyle.Width(IconRow), mygostyle.Height(IconRow), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.NoShrink(true)).Children(func() {
		theme.Icon("xmark", 13, theme.Roles.DangerInk)
	})
}
