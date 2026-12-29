package mobile

import (
	"fmt"
	"reflect"
	"slices"

	"github.com/egoist/mygo"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/timeline"
	"glitched-nova/internal/visual"
)

const (
	rowReplyActions = "reply-actions"
	rowSetup        = "setup"
	rowThinking     = "thinking"
)

// chatRow is one row of the phone's chat: a message, work from the timeline
// the desktop shows too, or a call of an open group. Every call has a row of
// its own, so that the list holds the place of the one being read.
type chatRow struct {
	msgKey string
	entry  timeline.Entry
	call   toolCall
}

type chatRows struct {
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

// buildChatRows returns the rows of a thread's chat, its groups of tool calls
// closed. The desktop's cards of changed files are left out: the phone has
// nowhere to open them. It keeps opened, the calls of the open groups, as calls
// join a group or leave it to show as visuals.
func buildChatRows(st *state.AppState, opened map[string]bool, threadID string) chatRows {
	rows := chatRows{byKey: map[string]chatRow{}}
	add := rows.add
	th, ok := chatThread(st, threadID)
	msgs := st.MessagesFor(threadID)
	var left []protocol.TurnItem // the calls of an open group just before, which show as visuals now
	for _, e := range timeline.Build(st, threadID, th) {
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
		case timeline.KindUserMessage, timeline.KindCaptainBootstrap, timeline.KindAgentMessage, timeline.KindSummaryCard, timeline.KindErrorRow:
			key := msgs[e.MessageIdx].ID
			if key == "" {
				key = fmt.Sprintf("msg-%d", e.MessageIdx)
			}
			// One key for a message whatever it shows, so that one that ends
			// in an error stays the same row.
			add("m-"+key, chatRow{msgKey: key})
		case timeline.KindVisual:
			// A widget and a page may have the same ID.
			add(e.Key+"-"+string(e.Visual.VisualKind), chatRow{entry: e})
		case timeline.KindActivityCluster, timeline.KindNotificationCard, timeline.KindImageGallery, timeline.KindVisualError:
			add(e.Key, chatRow{entry: e})
		case timeline.KindWaitingMarker:
			if len(e.Items) > 0 { // a subagent; rowThinking stands for the agent itself
				add(e.Key, chatRow{entry: e})
			}
		}
	}
	// Reply actions whose reply isn't loaded still show.
	if len(st.UnattachedReplyActionsFor(threadID)) > 0 {
		add(rowReplyActions, chatRow{})
	}
	if st.PendingLaunch(threadID) != nil {
		add(rowSetup, chatRow{})
	} else if ok && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "") {
		add(rowThinking, chatRow{})
	}
	return rows
}

// withOpenCalls returns rows with those of the calls of the open groups.
func (r chatRows) withOpenCalls(opened map[string]bool) chatRows {
	out := chatRows{keys: make([]string, 0, len(r.keys)), byKey: make(map[string]chatRow, len(r.keys))}
	for _, k := range r.keys {
		row := r.byKey[k]
		out.add(k, row)
		if row.entry.Kind != timeline.KindActivityCluster || !clusterOpen(opened, row.entry.Items) {
			continue
		}
		for i, it := range row.entry.Items {
			call := newToolCall(it)
			call.last = i == len(row.entry.Items)-1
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

// renderChatTimeline is the conversation. It makes only the rows in view, and
// the row at the top stays where it is as rows above it change.
func renderChatTimeline(st *state.AppState, s *Shell, threadID string) {
	c := ui.Current()
	s.ensureMaps()
	s.showChatScroll(threadID)
	built := ui.NewMemoFunc(func() chatRows {
		_ = st.Track(state.DomainThreads, state.DomainData)
		_ = st.TrackThreadMessages(threadID)
		return buildChatRows(st, s.ExpandedItems, threadID)
	}, nil)
	rows := ui.NewMemoFunc(func() chatRows {
		_ = s.track()
		return built.Get().withOpenCalls(s.ExpandedItems)
	}, nil)
	keys, shown := s.chatKeysFrom(threadID, ui.NewMemoFunc(func() []string { return rows.Get().keys }, slices.Equal).Get)

	ui.Show(func() bool { return len(keys()) > 0 }, func() {
		ui.List(keys, func(k string) string { return k }, func(k string, _ ui.ListRow) {
			row := ui.Untrack(rows.Get).byKey[k]
			if row.call.title != "" {
				call := ui.NewMemo(func() toolCall { return rows.Get().byKey[k].call })
				ui.Dynamic(func() { renderToolCall(theme.Current(), k, call.Get()) })
				return
			}
			// The gap above a row is its own: the calls of a group have none.
			ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(ScreenMargin, 0, 0, 0)).Children(func() {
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
				case rowThinking:
					renderThinkingRow()
					return
				}
				if row.msgKey != "" {
					renderMessageItem(st, s, threadID, row.msgKey)
					return
				}
				entry := func() timeline.Entry { return rows.Get().byKey[k].entry }
				if row.entry.Kind == timeline.KindActivityCluster {
					renderActivityCluster(s, k, func() []protocol.TurnItem { return entry().Items })
					return
				}
				same := ui.NewMemoFunc(entry, func(a, b timeline.Entry) bool { return reflect.DeepEqual(a, b) })
				ui.Dynamic(func() {
					_ = st.Track(state.DomainData)
					_ = s.track()
					renderWorkRow(st, s, theme.Current(), threadID, same.Get())
				})
			})
		}).
			OnWidth(func(float32) { c.Post(shown) }).
			Key("mobile-chat-scroll-"+threadID).
			TrackScroll(s.ChatScroll).
			Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill), mygostyle.Padding(0, ScreenMargin, ScreenMargin, ScreenMargin))
	}, func() {
		ui.ScrollView().Key("mobile-chat-empty-"+threadID).
			Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill)).
			Children(func() {
				ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(ScreenMargin)).Children(func() {
					renderChatEmpty(st, s, threadID)
				})
			})
	})
}

// renderWorkRow draws the work that is not collapsed: cards and visuals.
func renderWorkRow(st *state.AppState, s *Shell, p theme.Palette, threadID string, e timeline.Entry) {
	if len(e.Items) == 0 {
		return
	}
	key := nonEmpty(e.Items[0].ID, e.Key)
	switch e.Kind {
	case timeline.KindNotificationCard:
		renderMobileNotificationCard(st, s, p, key, e.Items[0])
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
		ui.Row().Key("m-wait-"+key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(8)).Children(func() {
			StatusGlyph(StatusRunning)
			Label(Meta, e.Title, p.TextSecondary).Style(mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
		})
	}
}

// chatKeysFrom returns the keys of the rows to show, from keysFn. A list shown
// again finds its place by the number of the row at its top. So it starts with
// the rows it had when it was last shown, and holds the place by row as those
// that have come since join them, once shown is called.
func (s *Shell) chatKeysFrom(threadID string, keysFn func() []string) (keys func() []string, shown func()) {
	if s.chatKeys == nil {
		s.chatKeys = map[string][]string{}
	}
	before := ui.NewSignal(s.chatKeys[threadID])
	if slices.Equal(before.Peek(), ui.Untrack(keysFn)) {
		before.Set(nil)
	}
	ui.Watch(keysFn, func(keys, _ []string) { s.chatKeys[threadID] = keys })
	return func() []string {
		if old := before.Get(); len(old) > 0 {
			return old
		}
		return keysFn()
	}, func() { before.Set(nil) }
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
func renderActivityCluster(s *Shell, key string, itemsFn func() []protocol.TurnItem) {
	isOpen := func() bool {
		_ = s.track()
		return clusterOpen(s.ExpandedItems, itemsFn())
	}
	statsFn := ui.NewMemo(func() timeline.ClusterStats { return timeline.Stats(itemsFn()) }).Get

	card := ui.Column().Key("m-" + key)
	cardSlice(card, func() bool { return true }, func() bool { return !isOpen() }).Children(func() {
		head := ui.Row().Key("m-hdr-"+key).
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(HitMin), mygostyle.Padding(6, ScreenMargin), mygostyle.Gap(rowGap), mygostyle.Align(mygostyle.Center)).
			Role(ui.RoleButton).
			Label(func() string { return clusterLabel(statsFn()) }).
			Expanded(isOpen).
			OnClick(func() {
				mygo.Haptics.Selection()
				items := itemsFn()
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
				default:
					StatusGlyph(StatusSettled)
				}
				Label(MetaStrong, clusterLine(stats), ink).Style(mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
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

// clusterLine is the line for a cluster, short enough for the narrowest phone.
// It tells of failures also while other calls run, which the glyph shows.
func clusterLine(s timeline.ClusterStats) string {
	if s.Failed == 0 {
		return s.Label()
	}
	return timeline.ClusterStats{Total: s.Total, Failed: s.Failed}.Label()
}

// clusterLabel is clusterLine for assistive technology, which hears no glyph.
func clusterLabel(s timeline.ClusterStats) string {
	if s.Failed > 0 && s.Running > 0 {
		return fmt.Sprintf("%s · %d running", clusterLine(s), s.Running)
	}
	return clusterLine(s)
}

// toolCall is what the phone shows of a tool call.
type toolCall struct {
	title, detail, err string
	phase              protocol.TurnItemPhase
	last               bool // in its group
}

func newToolCall(it protocol.TurnItem) toolCall {
	title := nonEmpty(it.Title, nonEmpty(it.ToolName, nonEmpty(string(it.Kind), "Tool")))
	if state.IsVisualPreviewTool(it.ToolName) {
		title = "Previewed visual"
		if it.Phase == protocol.TurnPhaseForming || it.Phase == protocol.TurnPhaseRunning {
			title = "Previewing visual"
		}
	}
	return toolCall{title: title, detail: it.InputSummary, err: it.Error, phase: it.Phase}
}

// renderToolCall is one tool call of an open group: a status glyph, the title,
// the argument in mono on a second line, and why it failed.
func renderToolCall(p theme.Palette, key string, call toolCall) {
	cardSlice(ui.Column().Key("m-"+key), func() bool { return false }, func() bool { return call.last }).Children(func() {
		theme.Divider().Style(mygostyle.Margin(0, 0, 0, ScreenMargin+IconRow+rowGap))
		ui.Row().
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(RowHeight), mygostyle.Padding(10, ScreenMargin), mygostyle.Gap(rowGap), mygostyle.Align(mygostyle.Center)).
			Children(func() {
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
					Label(MetaStrong, call.title, p.Text).Style(mygostyle.SingleLine(true))
					if call.detail != "" {
						Label(Mono, call.detail, p.TextMuted).Style(mygostyle.SingleLine(true))
					}
					if call.err != "" {
						Label(Mono, call.err, p.DangerInk).Style(mygostyle.MaxLines(3))
					}
				})
			})
	})
}

func failedGlyph(p theme.Palette) {
	ui.Row().Style(mygostyle.Width(IconRow), mygostyle.Height(IconRow), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.NoShrink(true)).Children(func() {
		theme.Icon("xmark", 13, p.DangerInk)
	})
}
