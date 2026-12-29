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

// chatRow is one row of the phone's chat: a message, or work from the
// timeline the desktop shows too.
type chatRow struct {
	msgKey string
	entry  timeline.Entry
}

type chatRows struct {
	keys  []string
	byKey map[string]chatRow
}

// buildChatRows returns the rows of a thread's chat. The desktop's cards of
// changed files are left out: the phone has nowhere to open them. A group with
// a call in opened is open, and its new calls join opened, so it stays open
// also when its first call leaves it to show as a visual.
func buildChatRows(st *state.AppState, opened map[string]bool, threadID string) chatRows {
	rows := chatRows{byKey: map[string]chatRow{}}
	add := func(key string, row chatRow) {
		if _, dup := rows.byKey[key]; dup {
			return
		}
		rows.keys = append(rows.keys, key)
		rows.byKey[key] = row
	}
	th, ok := chatThread(st, threadID)
	msgs := st.MessagesFor(threadID)
	for _, e := range timeline.Build(st, threadID, th) {
		switch e.Kind {
		case timeline.KindUserMessage, timeline.KindCaptainBootstrap, timeline.KindAgentMessage, timeline.KindSummaryCard, timeline.KindErrorRow:
			key := msgs[e.MessageIdx].ID
			if key == "" {
				key = fmt.Sprintf("msg-%d", e.MessageIdx)
			}
			// One key for a message whatever it shows, so that one that ends
			// in an error stays the same row.
			add("m-"+key, chatRow{msgKey: key})
		case timeline.KindActivityCluster:
			if clusterOpen(opened, e.Items) {
				setClusterOpen(opened, e.Items, true)
			}
			add(e.Key, chatRow{entry: e})
		case timeline.KindVisual:
			// A widget and a page may have the same ID.
			add(e.Key+"-"+string(e.Visual.VisualKind), chatRow{entry: e})
		case timeline.KindNotificationCard, timeline.KindImageGallery, timeline.KindVisualError:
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
	s.ensureMaps()
	s.showChatScroll(threadID)
	rows := ui.NewMemoFunc(func() chatRows {
		_ = st.Track(state.DomainThreads, state.DomainData)
		_ = st.TrackThreadMessages(threadID)
		return buildChatRows(st, s.ExpandedItems, threadID)
	}, nil)
	keys := ui.NewMemoFunc(func() []string { return rows.Get().keys }, slices.Equal)

	ui.Show(func() bool { return len(keys.Get()) > 0 }, func() {
		ui.List(keys.Get, func(k string) string { return k }, func(k string, _ ui.ListRow) {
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
			row := ui.Untrack(rows.Get).byKey[k]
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
		}).
			Key("mobile-chat-scroll-"+threadID).
			TrackScroll(s.ChatScroll).
			Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.Width(mygostyle.Fill), mygostyle.Padding(ScreenMargin), mygostyle.Gap(16))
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

// renderActivityCluster is a run of tool calls: one line, which a tap opens to
// a row for each call.
func renderActivityCluster(s *Shell, key string, itemsFn func() []protocol.TurnItem) {
	isOpen := func() bool {
		_ = s.track()
		return clusterOpen(s.ExpandedItems, itemsFn())
	}
	statsFn := ui.NewMemo(func() timeline.ClusterStats { return timeline.Stats(itemsFn()) }).Get

	card := ui.Column().Key("m-"+key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Radius(RadiusGroup), mygostyle.Overflow(mygostyle.Clip))
	CardFill(card, theme.Palette{}).Children(func() {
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

		ui.Show(isOpen, func() {
			calls := ui.NewMemoFunc(func() []toolCall { return toolCalls(itemsFn()) }, slices.Equal).Get
			ui.For(func() []string {
				list := calls()
				keys := make([]string, len(list))
				for i := range list {
					keys[i] = list[i].key
				}
				return keys
			}, func(k string) string { return k }, func(k string) {
				call := ui.NewMemo(func() toolCall {
					list := calls()
					if i := slices.IndexFunc(list, func(c toolCall) bool { return c.key == k }); i >= 0 {
						return list[i]
					}
					return toolCall{}
				})
				ui.Column().Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
					theme.Divider().Style(mygostyle.Margin(0, 0, 0, ScreenMargin+IconRow+rowGap))
					ui.Dynamic(func() { renderToolCall(theme.Current(), call.Get()) })
				})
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
	key, title, detail, err string
	phase                   protocol.TurnItemPhase
}

func toolCalls(items []protocol.TurnItem) []toolCall {
	calls := make([]toolCall, len(items))
	for i, it := range items {
		title := nonEmpty(it.Title, nonEmpty(it.ToolName, string(it.Kind)))
		if state.IsVisualPreviewTool(it.ToolName) {
			title = "Previewed visual"
			if it.Phase == protocol.TurnPhaseForming || it.Phase == protocol.TurnPhaseRunning {
				title = "Previewing visual"
			}
		}
		calls[i] = toolCall{key: nonEmpty(it.ID, fmt.Sprintf("ti-%d", i)), title: title, detail: it.InputSummary, err: it.Error, phase: it.Phase}
	}
	return calls
}

// renderToolCall is one tool call in its cluster: a status glyph, the title,
// the argument in mono on a second line, and why it failed.
func renderToolCall(p theme.Palette, call toolCall) {
	ui.Row().Key("ti-"+call.key).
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
}

func failedGlyph(p theme.Palette) {
	ui.Row().Style(mygostyle.Width(IconRow), mygostyle.Height(IconRow), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.NoShrink(true)).Children(func() {
		theme.Icon("xmark", 13, p.DangerInk)
	})
}
