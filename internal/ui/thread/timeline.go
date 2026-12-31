package thread

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/annotate"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/chat"
	"glitched-nova/internal/ui/hostplace"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/mermaid"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/tile"
	"glitched-nova/internal/ui/timeline"
	"glitched-nova/internal/ui/toolview"
	"glitched-nova/internal/ui/visuals"
)

type timelineEntry = timeline.Entry

const (
	entryUserMessage      = timeline.KindUserMessage
	entryCaptainBootstrap = timeline.KindCaptainBootstrap
	entryAgentMessage     = timeline.KindAgentMessage
	entryThinking         = timeline.KindThinking
	entryActivityCluster  = timeline.KindActivityCluster
	entryNotificationCard = timeline.KindNotificationCard
	entryVisualError      = timeline.KindVisualError
	entryVisual           = timeline.KindVisual
	entryEarlier          = timeline.KindEarlier
	entryImageGallery     = timeline.KindImageGallery
	entryDiffCard         = timeline.KindDiffCard
	entryWaitingMarker    = timeline.KindWaitingMarker
	entryBackgroundMarker = timeline.KindBackgroundMarker
	entryTurn             = timeline.KindTurn
	entryNeedsYouMarker   = timeline.KindNeedsYouMarker
	entrySummaryCard      = timeline.KindSummaryCard
	entryErrorRow         = timeline.KindErrorRow
	entrySetupProgress    = timeline.KindSetupProgress
	entryReplyActions     = timeline.KindReplyActions
	entryPlan             = timeline.KindPlan
	entryAnswers          = timeline.KindAnswers
)

// chatViewState stores persistent per-thread timeline state using retained signals.
type chatViewState struct {
	ListEl            *ui.Signal[*ui.ListElement[timelineEntry, string]]
	Scroll            *ui.ScrollState
	FollowEnd         *ui.Signal[bool]
	ExpandedCluster   map[string]*ui.Signal[bool]
	ExpandedToolOut   map[string]*ui.Signal[bool]
	ExpandedReason    map[string]*ui.Signal[bool]
	ExpandedSummary   map[string]*ui.Signal[bool]
	ExpandedBootstrap map[string]*ui.Signal[bool]
	LoadingFullOut    map[string]*ui.Signal[bool]
	CopiedMsgID       *ui.Signal[string]
	OpenAnnotation    *ui.Signal[string] // the sent annotation card opened to its detail, by message and attachment ID
	MarkdownOpts      *markdown.Options
	UserMarkdownOpts  *markdown.Options
	UserMarkdown      state.UserMarkdownCache
	// MarkdownDark and MarkdownColors record the appearance and custom colors
	// MarkdownOpts were made with; MarkdownRev counts changes that remake views.
	MarkdownDark       bool
	MarkdownColors     theme.Overrides
	MarkdownRev        *ui.Signal[int]
	NotifPreviews      state.PlainPreviewCache
	History            *chat.History
	Find               *chat.Find
	Folds              *chat.Folds
	OlderLoading       *ui.Signal[bool]
	TocOpen            *ui.Signal[bool]
	TocTab             *ui.Signal[string]
	TocScrolledTo      string
	VisualChrome       map[string]*visuals.ChromeState
	VisualWidgetStates map[string]*visuals.WidgetState
	VisualSpecs        map[string]*cachedWidgetSpec
	VisualSpecRev      *ui.Signal[uint64]
	VisualImages       *visuals.ImageCache
}

func newChatViewState() *chatViewState {
	return &chatViewState{
		ListEl:             ui.NewSignal[*ui.ListElement[timelineEntry, string]](nil).OwnedWrite(),
		Scroll:             ui.NewScrollState(),
		FollowEnd:          ui.NewSignal(true),
		ExpandedCluster:    make(map[string]*ui.Signal[bool]),
		ExpandedToolOut:    make(map[string]*ui.Signal[bool]),
		ExpandedReason:     make(map[string]*ui.Signal[bool]),
		ExpandedSummary:    make(map[string]*ui.Signal[bool]),
		ExpandedBootstrap:  make(map[string]*ui.Signal[bool]),
		LoadingFullOut:     make(map[string]*ui.Signal[bool]),
		MarkdownRev:        ui.NewSignal(0),
		CopiedMsgID:        ui.NewSignal(""),
		OpenAnnotation:     ui.NewSignal(""),
		OlderLoading:       ui.NewSignal(false),
		TocOpen:            ui.NewSignal(false),
		TocTab:             ui.NewSignal(""),
		VisualChrome:       make(map[string]*visuals.ChromeState),
		VisualWidgetStates: make(map[string]*visuals.WidgetState),
		VisualSpecs:        make(map[string]*cachedWidgetSpec),
		VisualSpecRev:      ui.NewSignal(uint64(0)),
	}
}

func boolSignalFromMap(m *map[string]*ui.Signal[bool], key string) *ui.Signal[bool] {
	if *m == nil {
		*m = make(map[string]*ui.Signal[bool])
	}
	if s, ok := (*m)[key]; ok && s != nil {
		return s
	}
	s := ui.NewSignal(false)
	(*m)[key] = s
	return s
}

func (ts *chatViewState) clusterOpen(key string) *ui.Signal[bool] {
	return boolSignalFromMap(&ts.ExpandedCluster, key)
}

func (ts *chatViewState) toolOutOpen(key string) *ui.Signal[bool] {
	return boolSignalFromMap(&ts.ExpandedToolOut, key)
}

func (ts *chatViewState) reasonOpen(key string) *ui.Signal[bool] {
	return boolSignalFromMap(&ts.ExpandedReason, key)
}

func (ts *chatViewState) summaryOpen(key string) *ui.Signal[bool] {
	return boolSignalFromMap(&ts.ExpandedSummary, key)
}

func (ts *chatViewState) bootstrapOpen(key string) *ui.Signal[bool] {
	return boolSignalFromMap(&ts.ExpandedBootstrap, key)
}

func (ts *chatViewState) loadingFullOut(key string) *ui.Signal[bool] {
	return boolSignalFromMap(&ts.LoadingFullOut, key)
}

// ThreadWorkspaceView renders Nova's full tiling workspace for threadID, wiring
// ChatView into PaneChat tabs and delegating all other pane kinds to renderPane.
func ThreadWorkspaceView(st *state.AppState, threadID string, renderPane tile.PaneRenderer) ui.Element {
	return tile.Surface(st, threadID, func(tab state.PaneTab, leafID string, active bool) ui.Element {
		if tab.Kind == state.PaneChat {
			return ChatView(st, threadID)
		}
		if renderPane != nil {
			return renderPane(tab, leafID, active)
		}
		label, icon := state.PaneKindMeta(tab.Kind)
		title := tab.Title
		if title == "" {
			title = label
		}
		return theme.EmptyState(icon, title, "Open pane "+title, nil)
	})
}

// ChatView renders Nova's complete Thread Chat column:
//   - Virtualized ui.List timeline with FollowEnd auto-scroll + floating ScrollToEndPill
//   - UserMessage (edit, retry, < 1/N > branch version switcher)
//   - AgentMessage (live markdown.Stream / markdown.View, reasoning disclosure, copy, file/PR chips)
//   - Collapsible ActivityCluster / ToolRow (forming/running/done/failed + Spinner + live output tail + Load full output)
//   - Inline DiffCard (click jumps to Diffs pane)
//   - WaitingMarker (subagent/operation status + cancel)
//   - SummaryCard / CompactionMarker and ErrorRow
//   - Right-edge message table of contents rail (chat_toc.go)
//   - Inline Takeover cards (Clarify, Permission, EnvRequest)
//   - MessageQueue + Rich Composer + ComposerFooter
func ChatView(st *state.AppState, threadID string) ui.Element {
	c := ui.Current()
	if st == nil {
		st = state.NewAppState(nil)
	}
	pFn := func() theme.Palette {
		st.Track(state.DomainTheme)
		return threadPaletteCtx(c, st)
	}
	canvasBgFn := func() mygostyle.Color {
		st.Track(state.DomainTheme)
		if st.HasCanvasBackground() {
			return mygostyle.Color{}
		}
		return pFn().Canvas
	}

	root := ui.Column().Key("chat-view-"+threadID).
		Style(mygostyle.Grow(1), mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill), mygostyle.Background(canvasBgFn), mygostyle.Overflow(mygostyle.Clip))

	ts := newChatViewState()
	ts.History = chat.NewHistory(st, threadID)
	ts.Find = chat.NewFind(st, threadID)
	ts.Folds = chat.NewFolds()
	ts.Folds.AtEnd = func() bool {
		list := ts.ListEl.Peek()
		return list == nil || list.AtEnd()
	}
	editor := st.MessageEdits(threadID).Open
	ui.OnCleanup(func() {
		ts.History.Close()
		if editor.Peek().Pane == ts {
			editor.Set(state.MessageEditor{})
		}
		if ts.VisualImages != nil {
			ts.VisualImages.Close()
		}
		for _, ws := range ts.VisualWidgetStates {
			ws.Close()
		}
	})
	cs := newComposerStateFor(st, threadID)
	cs.takeDraft(st, threadID)
	cs.keepDraft(c, st)
	attachThreadDropTarget(root, st, cs, threadID, func() bool { return st.PendingLaunch(threadID) != nil })
	// Drain initial "Add to chat" quotes into Draft before TextArea mounts.
	if quotes := st.TakeChatQuotes(threadID); len(quotes) > 0 {
		d, anns := quotesIntoDraft(cs.Draft.Peek(), quotes)
		cs.mountAnnotations = anns
		postMountAnnotations(c, st, cs, threadID)
		cs.Draft = ui.NewSignal(d)
		cs.PendingCaretEnd = true
		c.Post(func() {
			if cs.Editor.Valid() {
				cs.Editor.Focus()
			}
		})
	}
	applyRequestedComposerFocus := func() {
		if cs.Editor.Valid() && st.ConsumeComposerFocus(threadID) && len(st.RequestsShownIn(threadID)) == 0 {
			cs.Editor.Focus()
		}
	}
	c.Post(applyRequestedComposerFocus)
	ui.Watch(func() uint64 {
		return st.Track(state.DomainData, state.DomainNav, state.DomainModal, state.DomainPalette) + st.TrackThreadMessages(threadID)
	}, func(_, _ uint64) {
		if applyChatQuotes(st, cs, threadID) && cs.Editor.Valid() {
			ui.Flush()
			cs.editor.caretToEnd()
			cs.Editor.Focus()
		}
		applyRequestedComposerFocus()
	})

	// Markdown views take their theme as they mount. Rebuild options and
	// remount views when appearance or custom colors change, using concrete
	// palette colors so repeated custom themes never exhaust LightDark pairs.
	type mdThemeKey struct {
		dark bool
		ov   theme.Overrides
	}
	ui.Watch(func() mdThemeKey {
		st.Track(state.DomainTheme)
		return mdThemeKey{dark: theme.Current().Dark, ov: st.ThemeColors()}
	}, func(k, _ mdThemeKey) {
		if ts.MarkdownOpts != nil && k.dark == ts.MarkdownDark && k.ov == ts.MarkdownColors {
			return
		}
		remake := ts.MarkdownOpts != nil
		ts.MarkdownDark = k.dark
		ts.MarkdownColors = k.ov
		p := theme.PaletteFor(k.dark, k.ov)
		ts.MarkdownOpts = buildMarkdownOptions(st, threadID, p, c, true)
		// User bubbles sit on the card, so their prose reads at Text rank.
		ts.UserMarkdownOpts = buildMarkdownOptions(st, threadID, p, c, false)
		ts.UserMarkdownOpts.Theme.Text = p.Text
		if remake {
			ts.MarkdownRev.Set(ts.MarkdownRev.Peek() + 1)
		}
	})

	// Placeholders of threads that still start have nothing to load.
	ts.History.OnLoaded = func() { hydrateThreadVisualsAsync(st, threadID) }
	ts.History.Watch()

	isRunningFn := func() bool {
		st.Track(state.DomainThreads)
		th, ok := st.FindThread(threadID)
		return ok && th != nil && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "")
	}
	type timelineThreadMeta struct {
		status        protocol.ThreadStatus
		activeRunID   string
		pendingLaunch bool
		waitsForUser  bool
		retry         protocol.ProviderRetry
	}
	threadMetaMemo := ui.NewMemo(func() timelineThreadMeta {
		st.Track(state.DomainThreads, state.DomainData)
		th, _ := st.KnownThread(threadID)
		m := timelineThreadMeta{
			pendingLaunch: st.PendingLaunch(threadID) != nil,
		}
		if th != nil {
			m.status = th.Status
			m.activeRunID = th.ActiveRunID
			m.waitsForUser = st.WaitsForUser(th)
			if th.Retry != nil {
				m.retry = *th.Retry
			}
		}
		return m
	})
	allMemo := ui.NewMemoFunc(func() []timelineEntry {
		st.TrackThreadMessages(threadID)
		_ = threadMetaMemo.Get()
		th, _ := st.KnownThread(threadID)
		entries := timeline.Rows(st, threadID, th)
		if ts.hasMore(st, threadID) && len(entries) > 0 {
			entries = slices.Insert(entries, 0, timelineEntry{Kind: entryEarlier, Key: "earlier", MessageIdx: -1})
		}
		return entries
	}, nil)
	// What shows of them: finished turns are folded.
	entriesFn := ui.NewMemoFunc(func() []timelineEntry { return ts.Folds.Shown(allMemo.Get()) }, nil).Get
	// The rows of the list: the entries, and the room below a message just sent.
	rowsMemo := ui.NewMemoFunc(func() []timelineEntry {
		rows := slices.Clone(entriesFn())
		for i := range rows {
			rows[i].Part = timeline.Part{} // A row that is made asks for it, and stays as it changes.
		}
		if len(rows) > 0 && chat.HasRoom(st, threadID) {
			rows = append(rows, timelineEntry{Key: chat.RoomKey, MessageIdx: -1})
		}
		return rows
	}, nil)
	partOf := func(key string) func() timeline.Part {
		var last timeline.Part // stays if the row goes
		return func() timeline.Part {
			entries := entriesFn()
			if i := slices.IndexFunc(entries, func(e timelineEntry) bool { return e.Key == key }); i >= 0 {
				last = entries[i].Part
			}
			return last
		}
	}
	place := &chat.Place{
		Thread: threadID,
		Prompt: func(messageID string) string { return "user-" + messageID },
		Keys: ui.NewMemoFunc(func() []string {
			var keys []string
			for _, e := range rowsMemo.Get() {
				keys = append(keys, e.Key)
			}
			return keys
		}, slices.Equal).Get,
		Top: theme.Space16, Bottom: timelineEnd, Side: theme.Space24, Gap: theme.Space16,
	}

	ts.Find.Place = place

	stopActiveRun := func() { st.StopThread(threadRunCall(st), threadID) }

	compactThread := func() { st.CompactThread(threadID, ts.History.Reload) }

	forkCurrentThread := func() {
		forkThread(st, threadID, "")
	}

	rollbackCurrentThread := func(checkpointID string) {
		st.RollbackThread(threadID, checkpointID, ts.History.Reload)
	}

	// The user goes to the end, and not to a message that is still looked for.
	toEnd := func() {
		st.ClearPendingMessageJump(threadID)
		place.Stay()
		ts.FollowEnd.Set(true)
		if l := ts.ListEl.Peek(); l != nil {
			l.ScrollToEnd()
		}
	}

	root.Children(func() {
		// Drawn last, over the whole view.
		defer renderThreadDropOverlay("chat-link-drop-"+threadID, cs, pFn)
		// The thread header sits on the panel; the timeline scrolls under it.

		// 0. Compact thread action header (title, Boat VM status, plan mode badge, Fork & Rollback actions)
		renderThreadActionHeader(st, cs, threadID, forkCurrentThread, func() {
			rollbackCurrentThread("")
		}, ts.History.Reload)
		renderHistoryNotice(st, ts.History, threadID, func() bool { return len(entriesFn()) > 0 })
		messages := func() *chat.JumpList {
			list := ts.ListEl.Get()
			if list == nil {
				return nil
			}
			return &chat.JumpList{
				Show: func(row int) {
					ts.FollowEnd.Set(false)
					place.Linked()
					list.ScrollTo(row, mygostyle.Start)
				},
				Loading:  ts.OlderLoading.Get,
				Older:    func() { loadOlderThreadHistory(st, ts, threadID, nil) },
				OlderFor: func(done func(error)) { loadOlderThreadHistory(st, ts, threadID, done) },
			}
		}
		renderChatFind(st, ts, allMemo.Get, messages, func() {
			if cs.Editor.Valid() {
				cs.Editor.Focus()
			}
		})

		// 1. Timeline area (virtualized List + scroll-edge fade + right-edge message TOC rail + floating Jump to latest pill)
		timelineWrap := ui.Row().Key("chat-tl-wrap-"+threadID).
			Style(mygostyle.Grow(1), mygostyle.Width(mygostyle.Fill), mygostyle.Overflow(mygostyle.Clip))

		timelineWrap.Children(func() {
			listBox := ui.Column().Key("chat-tl-col-"+threadID).
				Style(mygostyle.Grow(1), mygostyle.Height(mygostyle.Fill), mygostyle.Overflow(mygostyle.Clip))

			listBox.Children(func() {
				chat.Jump{
					Thread:  threadID,
					History: func() *chat.History { return ts.History },
					Row: func(messageID string) int {
						msgs := st.MessagesFor(threadID)
						return slices.IndexFunc(entriesFn(), func(e timelineEntry) bool {
							return e.MessageIdx >= 0 && e.MessageIdx < len(msgs) && msgs[e.MessageIdx].ID == messageID
						})
					},
					Unfold: func(messageID string) bool {
						return ts.Folds.Unfold(ui.Untrack(allMemo.Get), st.MessagesFor(threadID), messageID)
					},
					List: messages,
				}.Watch(st)
				ui.Show(func() bool { return len(entriesFn()) == 0 }, func() {
					ui.Dynamic(func() {
						st.Track(state.DomainThreads)
						title := "Start the conversation"
						if th, ok := st.FindThread(threadID); ok && th != nil && th.Title != "" {
							title = th.Title
						}
						st.Track(state.DomainData, state.DomainMessages, state.DomainConnection)
						if n := ts.History.Notice(); n.Title != "" {
							theme.EmptyState(n.Icon, n.Title, n.Detail, historyAction(st, ts.History, "chat-empty-history-"+threadID, n, theme.SizeDefault))
						} else {
							theme.EmptyState("bubble.left.and.bubble.right", title, "Send a prompt below or type / for commands and @ to reference files.", nil)
						}
					})
				}, func() {
					list := ui.List(rowsMemo.Get, func(e timelineEntry) string { return e.Key }, func(entry timelineEntry, _ ui.ListRow) {
						place.Row(entry.Key, func() {
							maxW := theme.ReadingWidth
							if entry.Kind == entryVisual || entry.Kind == entryImageGallery {
								maxW = max(theme.ReadingWidth, visualTimelineMaxWidth)
							}
							ui.Column().
								Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center)).
								Children(func() {
									ui.Column().
										Style(mygostyle.Width(mygostyle.Fill), mygostyle.MaxWidth(maxW)).
										Children(func() {
											renderTimelineRow(st, ts, threadID, entry, partOf(entry.Key), stopActiveRun, c)
										})
								})
						})
					}).
						FollowEnd().
						FollowAnimation(ui.Smooth)
					list.Key("chat-list-"+threadID).
						TrackScroll(ts.Scroll).
						Style(mygostyle.Grow(1), mygostyle.Width(mygostyle.Fill), mygostyle.Padding(place.Top, place.Side, place.Bottom, place.Side), mygostyle.Gap(place.Gap))
					chat.WatchPlace(st, place, list)
					ts.ListEl.Set(list)
					ui.OnCleanup(func() {
						if ts.ListEl.Peek() == list {
							ts.ListEl.Set(nil)
						}
					})

					// Smooth Glitched scroll-edge fade directly above the floating composer
					// (omitted when a canvas background effect is active so it shines through).
					ui.Show(func() bool {
						st.Track(state.DomainTheme)
						return !st.HasCanvasBackground()
					}, func() {
						ui.DynamicOn(func() mygostyle.Color { return pFn().Canvas }, func(canvas mygostyle.Color) {
							ui.Box().Key("chat-scroll-edge-"+threadID).
								Style(mygostyle.Position(mygostyle.Absolute), mygostyle.Bottom(0), mygostyle.Left(0), mygostyle.Right(0), mygostyle.Height(48)).
								PassThrough(true).
								Material(glass.ScrollEdge{Bottom: true, Background: canvas})
						})
					})

					// Floating frosted Jump to latest pill when scrolled up from the end.
					ui.Show(func() bool {
						l := ts.ListEl.Get()
						return l != nil && !l.AtEnd()
					}, func() {
						pillWrap := ui.Row().Key("scroll-end-wrap-"+threadID).
							Style(mygostyle.Position(mygostyle.Absolute), mygostyle.Bottom(14), mygostyle.Left(0), mygostyle.Right(0), mygostyle.Justify(mygostyle.Center)).
							PassThrough(true)
						pillWrap.Children(func() {
							pill := ui.ButtonBase().Key("scroll-end-pill-" + threadID).
								Label("Scroll to latest")
							theme.PopoverSurface(pill, ui.Untrack(pFn))
							pill.Style(
								mygostyle.Height(theme.SizeDefault.Height()),
								mygostyle.Padding(0, theme.Space12),
								mygostyle.Align(mygostyle.Center),
								mygostyle.Gap(theme.Space6),
								mygostyle.Cursor(mygostyle.CursorPointer),
								mygostyle.Radius(theme.PillRadius),
								mygostyle.Dynamic(func() mygostyle.Attr {
									p := pFn()
									return mygostyle.Hover(mygostyle.Background(theme.Over(p.Hover, p.Popover)))
								}),
								theme.Enter(theme.EnterPop),
							)
							pill.OnScroll(func(ev ui.ScrollEvent) bool { return list.ScrollBy(ev.DY) })
							pill.OnClick(func() {
								toEnd()
							})
							pill.Children(func() {
								theme.Icon("arrow.down", 12, theme.Roles.TextSecondary)
								theme.SmallStrong.Apply(ui.Text("Jump to latest")).
									Style(mygostyle.TextColor(func() mygostyle.Color { return pFn().Text }), mygostyle.SingleLine(true))
							})
						})
					})
				})
			})

			// Right-edge message table of contents rail
			tlSize := timelineWrap.Size()
			renderChatTOC(st, ts, threadID, entriesFn, func() float32 { return tlSize.Get().Width })

			if st.ChatOverlay != nil {
				st.ChatOverlay(threadID, timelineWrap, root)
			}
		})

		// 2. Bottom dock in the reading column: takeovers, message queue, composer, env row.
		dock := ui.Column().Key("chat-dock-"+threadID).
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Padding(theme.Space4, theme.Space24, theme.Space12, theme.Space24), mygostyle.Background(canvasBgFn), mygostyle.NoShrink(true))

		dock.Children(func() {
			ui.Column().Key("chat-dock-inner-"+threadID).
				Style(mygostyle.Width(mygostyle.Fill), mygostyle.MaxWidth(theme.ReadingWidth), mygostyle.Gap(theme.Space8)).
				Children(func() {
					ui.Show(func() bool {
						st.Track(state.DomainData, state.DomainThreads)
						st.TrackThreadMessages(threadID)
						th, ok := st.FindThread(threadID)
						if !ok || th == nil || th.Status != protocol.ThreadStatusError || st.PendingLaunch(threadID) != nil {
							return false
						}
						_, inChat := chat.ErrorInChat(st, *th)
						return !inChat
					}, func() {
						renderThreadErrorBanner(st, cs, threadID)
					})
					ui.Show(func() bool {
						st.Track(state.DomainData, state.DomainThreads)
						return st.PendingLaunch(threadID) == nil
					}, func() {
						renderArchivedBanner(st, threadID)
						renderCutOffBanner(st, threadID)
						renderRateLimitBanner(st, threadID)
						renderSandboxGitHubBanner(st, threadID)
					})
					renderTakeoverStack(st, threadID, cs.typing, func(ts *takeoverUIState) { cs.takeovers = ts })
					renderUnsentMessages(st, threadID, func(commandID string) {
						if st.PendingLaunch(threadID) == nil {
							sendUnsentAgain(st, cs, threadID, commandID, ui.Untrack(isRunningFn))
						}
					})
					renderMessageQueue(st, threadID)
					renderTodoLine(st, threadID)

					submitAs := func(text, delivery string) {
						if st.PendingLaunch(threadID) != nil {
							return
						}
						files := cs.Attachments.Peek()
						if !sendThreadMessage(st, cs, threadID, text, files, ui.Untrack(isRunningFn), delivery) {
							_, atts := messageAttachments(threadID, files) // The composer empties itself.
							st.AddToDraft("", threadID, state.UnsentMessage{Text: text, Attachments: atts}.Draft())
						}
						toEnd()
					}
					view, docked := root.Size(), dock.Size()
					// The header stays, and two lines of the conversation.
					const above = theme.HeaderHeight + theme.Space16 + timelineEnd + 2*composerLineHeight
					renderComposer(st, cs, composerOptions{
						KeyPrefix: "chat-" + threadID,
						Room:      func() float32 { return view.Get().Height - docked.Get().Height - above },
						ThreadID:  threadID,
						IsHome:    false,
						IsRunningFn: func() bool {
							st.Track(state.DomainData, state.DomainThreads)
							return isRunningFn() && st.PendingLaunch(threadID) == nil
						},
						DisabledFn: func() bool {
							st.Track(state.DomainData, state.DomainThreads)
							return st.PendingLaunch(threadID) != nil
						},
						SubmitLabel: "Send",
						PlaceholderFn: func() string {
							st.Track(state.DomainData, state.DomainThreads)
							pl := st.PendingLaunch(threadID)
							if pl == nil {
								return ""
							}
							return pl.ComposerPlaceholder()
						},
						OnSubmit:   func(text string) { submitAs(text, "") },
						OnSubmitAs: submitAs,
						OnStop:     stopActiveRun,
						OnEscape: func() bool {
							open := ts.Find.Open.Peek()
							ts.Find.Open.Set(false)
							return open
						},
						OnCompact:  compactThread,
						OnFork:     forkCurrentThread,
						OnRollback: rollbackCurrentThread,
					})
					renderComposerFooter(st, cs, threadID)
				})
		})
	})

	return root
}

func renderThreadActionHeader(
	st *state.AppState,
	cs *composerState,
	threadID string,
	onFork func(),
	onRollback func(),
	onUndone func(),
) {
	titleFn := func() string {
		if st != nil {
			st.Track(state.DomainThreads)
			if th, ok := st.FindThread(threadID); ok && th != nil && strings.TrimSpace(th.Title) != "" {
				return th.Title
			}
		}
		return "Thread"
	}
	inPlanModeFn := func() bool {
		if cs != nil && cs.PermissionMode.Get() == protocol.PermissionPlan {
			return true
		}
		if st != nil {
			st.Track(state.DomainThreads)
			if th, ok := st.FindThread(threadID); ok && th != nil && st.ThreadAccess(th) == protocol.PermissionPlan {
				return true
			}
		}
		return false
	}

	ui.Row().Key("chat-hdr-"+threadID).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(theme.HeaderHeight), mygostyle.Padding(0, theme.Space8, 0, theme.Space16), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.SpaceBetween), mygostyle.Gap(theme.Space8), mygostyle.NoShrink(true)).
		Children(func() {
			ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8), mygostyle.Grow(1), mygostyle.MinWidth(0)).Children(func() {
				if st != nil {
					ui.DynamicOn(func() protocol.ThreadStatus {
						st.Track(state.DomainThreads)
						st.TrackThreadMessages(threadID)
						th, ok := st.FindThread(threadID)
						if !ok {
							return ""
						}
						if th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting || len(st.PendingRequestsFor(threadID)) > 0 {
							return protocol.ThreadStatusWaiting
						}
						return th.Status
					}, func(status protocol.ThreadStatus) {
						switch status {
						case protocol.ThreadStatusWaiting:
							theme.Lamp(mygostyle.Palette.Warning).Tooltip(state.WaitingForTitle)
						case protocol.ThreadStatusError:
							theme.Lamp(mygostyle.Palette.Danger).Tooltip("Run failed")
						case protocol.ThreadStatusWorking:
							theme.Activity(16, true)
						case protocol.ThreadStatusBackground:
							theme.Activity(16, false).PassThrough(false).Tooltip(state.BackgroundTitle)
						}
					})
				}
				renderThreadHeaderTitle(st, threadID, titleFn)
				renderBoatHeaderStatus(st, threadID)
				ui.Show(inPlanModeFn, func() {
					theme.TonalChip(theme.ToneInfo, "Plan mode")
				})
			})
			if !state.IsPendingLaunchID(threadID) {
				ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space2), mygostyle.NoShrink(true)).Children(func() {
					renderBrowserToggle(st, threadID)
					ghostAction("chat-hdr-fork-"+threadID, "Fork thread", "Fork", "arrow.triangle.branch", nil, onFork).
						Tooltip("Fork thread into a new conversation (/fork)")
					ghostAction("chat-hdr-rollback-"+threadID, "Rollback", "Rollback", "arrow.uturn.backward", nil, onRollback).
						Tooltip("Rollback workspace to latest checkpoint (/rollback)").
						Disabled(func() bool { return st.RollingBack(threadID) })
					renderUndoRollback(st, threadID, onUndone)
				})
			}
		})
	hairlineDivider(st)
}

// renderUndoRollback offers to undo the last rollback, as long as that loses
// nothing.
func renderUndoRollback(st *state.AppState, threadID string, onUndone func()) {
	// A run may have changed the files, or another app rolled back.
	ui.Watch(func() bool {
		st.Track(state.DomainThreads)
		th, ok := st.FindThread(threadID)
		return ok && th != nil && th.AtWork()
	}, func(_, _ bool) { st.ReadRollbackUndo(threadID) })
	ui.Untrack(func() struct{} { st.ReadRollbackUndo(threadID); return struct{}{} })
	ui.DynamicOn(func() string {
		if undo := st.RollbackUndo(threadID); undo != nil {
			return undo.ID
		}
		return ""
	}, func(id string) {
		if id == "" {
			return
		}
		ghostAction("chat-hdr-undo-rollback-"+threadID, "Undo rollback", "Undo rollback", "arrow.uturn.forward", nil, func() { st.UndoRollback(threadID, id, onUndone) }).
			Tooltip("Put the files back as they were before the rollback").
			Disabled(func() bool { return st.RollingBack(threadID) })
	})
}

// renderBrowserToggle renders the header's browser toggle, as
// AppState.BrowserToggle says: "Open browser" opens a page in a floating
// browser, "Show browser" brings up the hidden one, and, active, "Hide
// browser" puts it away; active and inert while a pane shows the page.
// It rebuilds only as its mode changes, and a click does what the toggle
// says then.
func renderBrowserToggle(st *state.AppState, threadID string) {
	if st.BrowserToggle == nil {
		return
	}
	ui.DynamicOn(func() state.BrowserToggleMode {
		mode, _ := st.BrowserToggle(threadID)
		return mode
	}, func(mode state.BrowserToggleMode) {
		if onBrowserToggleBuilt != nil {
			onBrowserToggleBuilt()
		}
		var label string
		switch mode {
		case state.BrowserToggleOpen:
			label = "Open browser"
		case state.BrowserToggleShow:
			label = "Show browser"
		case state.BrowserToggleHide:
			label = "Hide browser"
		case state.BrowserToggleInPane:
			label = "Browser is in a pane"
		default:
			return
		}
		on := mode == state.BrowserToggleHide || mode == state.BrowserToggleInPane
		b := theme.IconButton("globe", label, on).Key("chat-hdr-browser-" + threadID)
		if mode != state.BrowserToggleInPane {
			b.OnClick(func() {
				if _, toggle := st.BrowserToggle(threadID); toggle != nil {
					toggle()
				}
			})
		}
		if on {
			b.Style(mygostyle.Background(func() mygostyle.Color { return theme.Current().Accent.Alpha(0.18) }))
		}
	})
}

// onBrowserToggleBuilt, set by tests, hears each build of a header's
// browser toggle.
var onBrowserToggleBuilt func()

// ghostAction builds a compact ghost button showing text beside an optional
// icon, named label for assistive technology and tests. A non-zero ink
// replaces the ghost text color, as for a "Copied" confirmation.
func ghostAction[V ui.StringValue](key, label string, text V, icon string, inkFn func() mygostyle.Color, onClick func()) ui.Element {
	c := ui.Current()
	hovered := ui.NewSignal(false)
	pressed := ui.NewSignal(false)
	b := theme.ButtonFrame(key, theme.ButtonGhost, theme.SizeCompact, false).
		Label(label).
		OnHover(hovered.Set).
		OnPointer(func(ev ui.PointerEvent) {
			switch ev.Kind {
			case ui.PointerPress:
				if ev.Button == 0 {
					pressed.Set(true)
				}
			case ui.PointerRelease, ui.PointerCancel:
				pressed.Set(false)
			}
		})
	fgFn := func() mygostyle.Color {
		if inkFn != nil {
			if col := inkFn(); col != (mygostyle.Color{}) {
				return col
			}
		}
		p := theme.PaletteFromContext(c)
		if hovered.Get() || pressed.Get() {
			return p.Text
		}
		return p.TextSecondary
	}
	if inkFn != nil {
		b.Style(mygostyle.TextColor(fgFn))
	}
	b.OnClick(func() {
		if onClick != nil {
			onClick()
		}
	})
	b.Children(func() {
		if icon != "" {
			ui.Dynamic(func() {
				theme.Icon(icon, 12, fgFn())
			})
		}
		ui.Text(text).Style(mygostyle.SingleLine(true))
	})
	return b
}

// hoverReveal fades el out while reveal is false. It stays built and
// focusable, so the keyboard and tests reach it; the caller reveals it while
// its message is hovered or holds the focus.
func hoverReveal(el ui.Element, reveal func() bool) ui.Element {
	op := ui.AnimateTo(func() float32 {
		if reveal != nil && reveal() {
			return 1
		}
		return 0
	}, ui.Animation{Duration: theme.MotionFast, Ease: theme.EaseOut})
	return el.Style(ui.LiveOpacity(op))
}

// renderThreadHeaderTitle renders the header title. A Captain's title is
// renamed in place by double-click or its context menu's Rename….
func renderThreadHeaderTitle(st *state.AppState, threadID string, titleFn func() string) {
	c := ui.Current()
	isCaptain := false
	if st != nil && !state.IsPendingLaunchID(threadID) {
		if th, ok := st.FindThread(threadID); ok && th != nil && th.Kind == protocol.ThreadKindCaptain {
			isCaptain = true
		}
	}
	if !isCaptain {
		theme.Title.Apply(ui.Text(titleFn)).Tooltip(titleFn).
			Style(mygostyle.MinWidth(0), mygostyle.Shrink(1), mygostyle.TextColor(func() mygostyle.Color { return theme.PaletteFromContext(c).Text }), mygostyle.SingleLine(true))
		return
	}
	isEditingFn := func() bool {
		if st == nil {
			return false
		}
		st.Track(state.DomainThreads)
		return st.Rename.Editing(threadID, state.RenameSurfaceHeader)
	}
	rename := func() { st.BeginThreadRename(threadID, state.RenameSurfaceHeader) }
	ui.Show(isEditingFn, func() {
		draftSig := ui.NewSignal(st.Rename.Draft)
		theme.InlineEdit(draftSig, theme.InlineEditOptions{
			Label:     "Captain name",
			MaxLength: state.MaxThreadTitleLen,
			OnCommit: func() {
				st.Rename.Draft = draftSig.Peek()
				st.CommitThreadRename()
			},
			OnCancel: func() { st.CancelThreadRenameFor(threadID, state.RenameSurfaceHeader) },
		}).
			Key("chat-hdr-rename-" + threadID).
			Style(mygostyle.MaxWidth(420)).
			OnChange(func() {
				st.Rename.Draft = draftSig.Peek()
			})
	}, func() {
		el := ui.Row().Key("chat-hdr-title-"+threadID).
			Style(mygostyle.Align(mygostyle.Center), mygostyle.Shrink(1), mygostyle.MinWidth(0)).
			Tooltip("Double-click to rename").
			Children(func() {
				theme.Title.Apply(ui.Text(titleFn)).
					Style(mygostyle.TextColor(func() mygostyle.Color { return theme.PaletteFromContext(c).Text }), mygostyle.SingleLine(true))
			})
		el.PopoverMenu(func(m *ui.Menu) {
			st.Track(state.DomainThreads)
			if _, ok := st.FindThread(threadID); !ok {
				return // Deleted: an empty menu closes.
			}
			m.Item("Rename…").OnClick(rename)
			CaptainAccessMenu(m, st, threadID)
		})
		el.OnPointer(func(ev ui.PointerEvent) {
			if ev.Kind == ui.PointerPress && ev.Button == 0 && ev.Clicks == 2 {
				rename()
			}
		})
	})
}

// chatMarkdown makes a Markdown view with ts's options, the user bubble's
// when user is set, which offer no code to the terminal, anew whenever
// new custom colors remake the options.
func chatMarkdown(ts *chatViewState, user bool, view func(*markdown.Options)) {
	if ts == nil {
		view(nil)
		return
	}
	ui.DynamicOn(ts.MarkdownRev.Get, func(int) {
		if user {
			view(ts.UserMarkdownOpts)
		} else {
			view(ts.MarkdownOpts)
		}
	})
}

func buildMarkdownOptions(
	st *state.AppState,
	threadID string,
	p theme.Palette,
	c *ui.Context,
	enableShellRun bool,
) *markdown.Options {
	// Chat prose: the Prose step of the type scale, headings on the scale
	// above it, quiet inline code, code one step below the panel, and
	// tables and quotes drawn with hairlines and tone bars.
	prose := theme.Prose.Spec()
	def := markdown.DefaultTheme(c.Theme())
	def.FontSize = prose.Size
	def.LineHeight = prose.LineHeight
	def.Text = p.TextSecondary
	def.Muted = p.TextMuted
	def.Link = p.TextLink
	def.Strong = p.Text
	def.Code = def.Strong
	def.CodeBackground = p.Hover
	def.CodeSize = theme.Mono.Spec().Size / prose.Size
	def.CodeBlockBackground = p.CodeBg
	def.CodeBlockBorder = p.Hairline
	if p.Dark {
		def.CodeBlockBorder = p.CodeBg
	}
	def.CodeBlockRadius = theme.CardRadius
	def.ItemSpacing = 0.4
	def.ListIndent = 1.5
	def.QuoteBar = p.BorderStrong
	def.QuoteText = def.Text
	def.QuoteBarWidth = 2
	def.Alerts = [5]mygostyle.Color{p.InfoInk, p.SuccessInk, p.AccentInk, p.WarningInk, p.DangerInk}
	def.Rule = p.Hairline
	def.TableBorder = def.Rule
	def.Checkbox = p.Accent
	for i, style := range [6]theme.TextStyle{theme.Heading, theme.Title, theme.Prose, theme.Prose, theme.Prose, theme.Prose} {
		h := style.Spec()
		def.Headings[i] = markdown.HeadingStyle{Size: h.Size / prose.Size, Weight: 600, Color: def.Strong, Top: 1.4, Bottom: 0.4}
	}
	def.Headings[3].Weight, def.Headings[4].Weight, def.Headings[5].Weight = 500, 500, 500
	def.Headings[5].Color = def.Muted

	opts := &markdown.Options{
		Theme:      def,
		InlineLink: inlineReplyActions(st, threadID),
		SelectionMenu: func(m *ui.Menu, selection func() (string, string)) {
			m.Separator()
			m.Item(string(chat.AddToChat)).OnClick(func() {
				md, _ := selection()
				st.AddToChat(threadID, md)
			})
		},
		CodeLink: func(code string) (string, bool) {
			if dest, ok := st.ThreadCodeLink(code); ok {
				return dest, true
			}
			if state.LooksLikeFilePath(code) {
				return "file:" + code, true
			}
			return "", false
		},
		Resolve: state.PullLink,
		OnLink: func(dest string) {
			if ref, msgID, ok := state.ParseThreadLinkTarget(dest); ok {
				targetID := ref
				if resolved, found := st.ResolveThreadRef(ref); found {
					targetID = resolved
				}
				if msgID != "" {
					st.OpenOrFocusThreadMessage(targetID, msgID)
				} else {
					st.OpenOrFocusThread(targetID)
				}
				return
			}
			if route, ok := state.ParseNovaEntityRoute(dest); ok {
				st.Navigate(route)
				return
			}
			if path, line, ok := state.ParseFileTarget(dest); ok {
				panes.OpenFileFromChat(st, threadID, path, line)
				return
			}
			if st.FollowPullLink(c.Now(), threadID, dest, func() bool { return st.ThreadOnScreen(threadID) }, func(id string) {
				st.OpenPaneTab(threadID, "", state.PaneTab{
					Kind:       state.PanePR,
					Title:      "PR " + strings.TrimPrefix(dest, "pr:"),
					ResourceID: id,
					Closable:   true,
				})
			}, func(url string) { c.OpenURL(url) }) {
				return
			}
			if state.IsWebLink(dest) {
				c.OpenURL(dest)
			}
		},
	}
	var expand func(*ui.SVG, string)
	if st != nil {
		expand = st.VisualRuntime.SVGLightbox()
	}
	opts.Code = mermaid.CodeHooks(mermaid.Options{Palette: p, OnExpand: expand})
	if enableShellRun {
		opts.CodeBlock = func(b *markdown.CodeBlockView) {
			if !state.IsShellLanguage(b.Language) {
				markdown.DefaultCodeBlock(b)
				return
			}
			markdown.CodeBlockWithActions(b, func() {
				renderShellCodeRunButton(st, threadID, b, p, c)
			})
		}
	}
	return opts
}

func renderTimelineRow(
	st *state.AppState,
	ts *chatViewState,
	threadID string,
	entry timelineEntry,
	part func() timeline.Part, // of an agent's message
	onCancel func(),
	c *ui.Context,
) {
	switch entry.Kind {
	case entryEarlier:
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Justify(mygostyle.Center)).Children(func() {
			ui.DynamicOn(ts.OlderLoading.Get, func(loading bool) {
				label := "Load earlier messages"
				if loading {
					label = "Loading earlier messages…"
				}
				theme.Button("chat-earlier-"+threadID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: label, Loading: loading, Disabled: loading}).
					Label(label + " into the conversation"). // the message rail has one too
					OnClick(func() { loadOlderThreadHistory(st, ts, threadID, nil) })
			})
		})
	case entryUserMessage:
		if entry.MessageIdx >= 0 {
			renderUserMessage(st, ts, threadID, entry.MessageIdx)
		}
	case entryCaptainBootstrap:
		if entry.MessageIdx >= 0 {
			renderCaptainBootstrapMessage(st, ts, threadID, entry.MessageIdx)
		}
	case entryAgentMessage:
		if entry.MessageIdx >= 0 {
			renderAgentMessage(st, ts, threadID, entry.Key, entry.MessageIdx, part, c)
		}
	case entryThinking:
		if entry.MessageIdx >= 0 {
			renderThinking(st, ts, threadID, entry.Key, entry.MessageIdx, part, c)
		}
	case entryActivityCluster:
		renderActivityCluster(st, ts, threadID, entry.Key, entry.Items)
	case entryNotificationCard:
		if len(entry.Items) > 0 {
			renderNotificationCard(st, ts, entry.Key, entry.Items[0])
		}
	case entryPlan:
		renderPlanCard(st, ts, threadID, entry.Key, entry.Items[0].ID)
	case entryAnswers:
		renderAnswersCard(entry.Key, entry.Items[0])
	case entryVisual:
		renderVisualEntry(st, ts, threadID, entry)
	case entryImageGallery:
		renderImageGalleryEntry(st, ts, entry)
	case entryVisualError:
		renderVisualErrorRow(st, entry.Key, entry.Visual, nil)
	case entryDiffCard:
		renderDiffCard(st, threadID, entry.Key, entry.DiffPaths)
	case entryWaitingMarker:
		if len(entry.Items) > 0 { // A subagent, which nothing stops by itself.
			renderWaitingMarker(entry.Key, entry.Title, func() string { return entry.Detail }, nil)
			return
		}
		writes := chat.WritesText(st, threadID)
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(theme.SizeCompact.Height()+2*theme.Space4)).Children(func() {
			ui.Show(func() bool { return !writes() }, func() {
				renderWaitingMarker(entry.Key, entry.Title, chat.RunTime(st, threadID), onCancel)
			})
		})
	case entryBackgroundMarker:
		renderBackgroundMarker(st, threadID, entry.Key, onCancel)
	case entryTurn:
		renderTurnLine(st, ts, entry)
	case entryNeedsYouMarker:
		ui.Row().Key(entry.Key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space4, 0), mygostyle.Align(mygostyle.Center)).Children(func() {
			theme.WaitingSign(state.WaitingForTitle, theme.Small.Spec().Size)
		})
	case entrySummaryCard:
		renderSummaryCard(st, ts, entry.Key, entry.Title, entry.Detail, messageID(st, threadID, entry))
	case entryErrorRow:
		renderErrorRow(st, ts, threadID, entry.Key, entry.MessageIdx, entry.Detail)
	case entrySetupProgress:
		renderSetupProgressCard(st, threadID)
	case entryReplyActions:
		renderReplyActions(st, entry.Key, threadID, func() []protocol.ReplyAction {
			return st.UnattachedReplyActionsFor(threadID)
		})
	}
}

func renderSetupProgressCard(st *state.AppState, threadID string) {
	if st == nil {
		return
	}
	c := ui.Current()
	plFn := func() *state.PendingLaunch {
		st.Track(state.DomainData, state.DomainThreads)
		st.TrackThreadMessages(threadID)
		return st.PendingLaunch(threadID)
	}
	pFn := func() theme.Palette {
		st.Track(state.DomainTheme)
		return threadPaletteCtx(c, st)
	}

	card := ui.Column().Key("setup-progress-card-"+threadID).
		Style(
			mygostyle.Width(mygostyle.Fill),
			mygostyle.Padding(theme.Space12, theme.Space16),
			mygostyle.Gap(theme.Space12),
			mygostyle.Radius(theme.CardRadius),
			mygostyle.Background(func() mygostyle.Color {
				p := pFn()
				if pl := plFn(); pl != nil && pl.Failed {
					return p.DangerSoft
				}
				return p.Card
			}),
			mygostyle.BorderWidth(func() float32 {
				if pl := plFn(); pl != nil && pl.Failed {
					return 0
				}
				return theme.HairlineWidth
			}),
			mygostyle.BorderColor(func() mygostyle.Color { return pFn().Border }),
		)

	card.Children(func() {
		ui.Dynamic(func() {
			pl := plFn()
			if pl == nil {
				return
			}
			c := ui.Current()
			p := pFn()

			title := "Setting up workspace…"
			if pl.Waiting {
				title = state.WaitingForHub
			} else if pl.Failed {
				title = "Setup failed"
			} else if strings.TrimSpace(pl.HostLabel) != "" {
				title = "Setting up " + strings.TrimSpace(pl.HostLabel) + "…"
			}

			var elapsedText string
			if !pl.StartedAt.IsZero() {
				now := c.Now()
				if now.Before(pl.StartedAt) {
					now = nowFn()
				}
				if !pl.Failed {
					elapsedText = timeline.FormatElapsed(now.Sub(pl.StartedAt))
				} else {
					end := now
					for i := len(pl.Steps) - 1; i >= 0; i-- {
						if !pl.Steps[i].EndedAt.IsZero() {
							end = pl.Steps[i].EndedAt
							break
						}
					}
					elapsedText = timeline.FormatElapsed(end.Sub(pl.StartedAt))
				}
			}

			// Header row: spinner or warning, title, elapsed time.
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.SpaceBetween), mygostyle.Gap(theme.Space8)).Children(func() {
				ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8), mygostyle.Grow(1), mygostyle.MinWidth(0)).Children(func() {
					if pl.Failed {
						theme.Icon("exclamationmark.triangle", theme.IconRow, p.DangerInk).Style(mygostyle.NoShrink(true))
						theme.Label(theme.Title, title, p.DangerInk).Style(mygostyle.SingleLine(true))
					} else {
						theme.Activity(16, true)
						theme.Label(theme.Title, title, p.Text).Style(mygostyle.SingleLine(true))
					}
				})
				if elapsedText != "" {
					theme.Tabular(theme.Label(theme.Small, elapsedText, p.TextMuted)).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
				}
			})

			// Target properties: host, project, branch, model.
			var chips []string
			if h := strings.TrimSpace(pl.HostLabel); h != "" {
				chips = append(chips, h)
			}
			if pn := strings.TrimSpace(pl.ProjectName); pn != "" {
				chips = append(chips, pn)
			}
			if br := strings.TrimSpace(pl.Branch); br != "" {
				chips = append(chips, br)
			}
			if pl.ModelID != "" || pl.ProviderID != "" {
				if ml := strings.TrimSpace(modelDisplayNameForHost(st, pl.HostID, pl.ProviderID, pl.ModelID)); ml != "" && ml != "Select model" {
					chips = append(chips, ml)
				}
			}
			if len(chips) > 0 {
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space6)).Children(func() {
					for idx, chip := range chips {
						ui.Row().Key(fmt.Sprintf("setup-chip-%s-%d", threadID, idx)).Children(func() {
							theme.NeutralChip(chip)
						})
					}
				})
			}

			// Ordered setup steps.
			if len(pl.Steps) > 0 {
				ui.Column().Key("setup-steps-"+threadID).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space8)).Children(func() {
					for _, step := range pl.Steps {
						s := step
						ui.Row().Key("setup-step-"+threadID+"-"+s.Key).
							Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Start), mygostyle.Gap(theme.Space8)).
							Children(func() {
								ui.Row().Style(mygostyle.Width(theme.IconRow+2), mygostyle.Height(theme.IconRow+2), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.NoShrink(true)).Children(func() {
									switch s.Status {
									case state.LaunchStepRunning:
										theme.Spinner(12, p.AccentInk)
									case state.LaunchStepDone:
										theme.Icon("checkmark.circle.fill", theme.IconControl, p.Success)
									case state.LaunchStepError:
										theme.Icon("exclamationmark.triangle", theme.IconControl, p.DangerInk)
									default:
										ui.Box().Style(mygostyle.Width(theme.Space8), mygostyle.Height(theme.Space8), mygostyle.Radius(theme.Space4), mygostyle.BorderWidth(theme.HairlineWidth), mygostyle.BorderColor(p.TextFaint))
									}
								})

								style, lblColor := theme.Body, p.TextFaint
								switch s.Status {
								case state.LaunchStepRunning:
									style, lblColor = theme.BodyStrong, p.Text
								case state.LaunchStepDone:
									lblColor = p.TextSecondary
								case state.LaunchStepError:
									style, lblColor = theme.BodyStrong, p.DangerInk
								}
								ui.Column().Style(mygostyle.Grow(1), mygostyle.Gap(theme.Space2)).Children(func() {
									theme.Label(style, s.Label, lblColor)
									if detail := strings.TrimSpace(s.Detail); detail != "" {
										theme.Label(theme.Small, detail, p.TextMuted)
									}
								})

								if s.Status == state.LaunchStepDone && !s.StartedAt.IsZero() && !s.EndedAt.IsZero() {
									if ms := s.EndedAt.Sub(s.StartedAt).Milliseconds(); ms > 0 {
										theme.Tabular(theme.Label(theme.Small, timeline.FormatDuration(ms), p.TextFaint)).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
									}
								}
							})
					}
				})
			}

			// Failure details, recovery hint, and Retry or Dismiss.
			if pl.Failed {
				errText := strings.TrimSpace(pl.Error)
				if errText == "" {
					errText = "Setup could not be completed."
				}
				ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space2)).Children(func() {
					theme.Label(theme.Body, errText, p.Text)
					theme.Label(theme.Small, state.ErrorRecoveryHint(errText), p.TextSecondary)
				})

				pendingID := pl.ID
				retryFn := pl.RetryFn
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space4)).Children(func() {
					if retryFn != nil {
						theme.Button("setup-retry-"+pendingID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "arrow.clockwise", Label: "Retry"}).
							OnClick(retryFn)
					}
					if pl.CanEditPrompt() {
						theme.Button("setup-edit-"+pendingID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "square.and.pencil", Label: "Edit"}).
							OnClick(func() { st.DismissLaunchToDraft(pendingID) })
						theme.Button("setup-discard-"+pendingID, theme.ButtonSpec{Variant: theme.ButtonDanger, Size: theme.SizeCompact, Icon: "xmark", Label: "Discard"}).
							OnClick(func() { st.DismissPendingLaunch(pendingID) })
					} else {
						theme.Button("setup-dismiss-"+pendingID, theme.ButtonSpec{Variant: theme.ButtonDanger, Size: theme.SizeCompact, Icon: "xmark", Label: "Dismiss"}).
							OnClick(func() { st.DismissLaunchToDraft(pendingID) })
					}
				})
			}
		})
	})
}

func renderCaptainBootstrapMessage(st *state.AppState, ts *chatViewState, threadID string, msgIdx int) {
	msgFn := func() *protocol.Message {
		if st == nil {
			return nil
		}
		st.TrackThreadMessages(threadID)
		msgs := st.MessagesFor(threadID)
		if msgIdx < 0 || msgIdx >= len(msgs) {
			return nil
		}
		m := msgs[msgIdx]
		return &m
	}
	initMsg := ui.Untrack(msgFn)
	if initMsg == nil {
		return
	}
	key := initMsg.ID
	if key == "" {
		key = "bootstrap"
	}
	c := ui.Current()
	var openSig *ui.Signal[bool]
	if ts != nil {
		openSig = ts.bootstrapOpen(key)
	}
	isOpen := func() bool { return openSig != nil && openSig.Get() }
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}
	toggleTextFn := func() string {
		if isOpen() {
			return "✦ Captain initialized · Hide instructions ▾"
		}
		return "✦ Captain initialized · Show instructions ▸"
	}

	ui.Column().Key("cap-boot-"+key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space8)).
		Children(func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center)).Children(func() {
				hovered := ui.NewSignal(false)
				pill := ui.ButtonBase().Key("cap-boot-toggle-"+key).
					Style(
						mygostyle.Height(theme.SizeCompact.Height()),
						mygostyle.Padding(0, theme.Space8),
						mygostyle.Radius(theme.ControlRadius),
						mygostyle.Align(mygostyle.Center),
						mygostyle.Cursor(mygostyle.CursorPointer),
						mygostyle.Background(func() mygostyle.Color {
							if hovered.Get() {
								return pFn().Hover
							}
							return mygostyle.Transparent
						}),
						theme.HoverFade,
					).
					Label(toggleTextFn).
					Expanded(isOpen).
					OnHover(hovered.Set)
				pill.OnClick(func() {
					if openSig != nil {
						openSig.Set(!openSig.Peek())
					}
				})
				pill.Children(func() {
					theme.Small.Apply(ui.Text(toggleTextFn)).Style(
						mygostyle.TextColor(func() mygostyle.Color {
							p := pFn()
							if hovered.Get() {
								return p.TextSecondary
							}
							return p.TextMuted
						}),
						mygostyle.SingleLine(true),
					)
				})
			})

			ui.Show(isOpen, func() {
				bodyFn := func() string {
					m := msgFn()
					if m == nil {
						return ""
					}
					return timeline.BootstrapText(*m)
				}
				ui.Show(func() bool { return bodyFn() != "" }, func() {
					theme.CardSurface(ui.Column().Key("cap-boot-body-"+key), theme.Palette{}).
						Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space12)).
						Children(func() {
							chatMarkdown(ts, true, func(o *markdown.Options) {
								ts.mark(markdown.View(func() string { return ts.UserMarkdown.Text(key, bodyFn()) }, o).Key("cap-boot-md-"+key), key, chat.FindText)
							})
						})
				})
			})
		})
}

func renderUserMessage(st *state.AppState, ts *chatViewState, threadID string, msgIdx int) {
	c := ui.Current()
	msgFn := func() *protocol.Message {
		if st == nil {
			return nil
		}
		st.TrackThreadMessages(threadID)
		msgs := st.MessagesFor(threadID)
		if msgIdx < 0 || msgIdx >= len(msgs) {
			return nil
		}
		m := msgs[msgIdx]
		return &m
	}
	initMsg := ui.Untrack(msgFn)
	if initMsg == nil {
		return
	}
	msgID := initMsg.ID
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}
	tkFn := func() novaTokens { return novaStyle(pFn()) }

	offers := func(a chat.Action) func() bool {
		return func() bool {
			m := msgFn()
			return m != nil && slices.Contains(chat.Actions(st, threadID, *m), a)
		}
	}

	waitingFn := func() bool {
		m := msgFn()
		return m != nil && m.SteerPending
	}

	// Right-aligned card bubble, its actions below. The time stays; the
	// actions show while the message is hovered or holds the focus.
	hovered := ui.NewSignal(false)
	msgCol := ui.Column().Key("umsg-" + msgID).OnHover(hovered.Set)
	revealFn := func() bool { return hovered.Get() || msgCol.FocusWithin() }

	msgCol.
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.End), mygostyle.Gap(theme.Space4)).
		Children(func() {
			editor := state.MessageEditor{Pane: ts, MessageID: msgID}
			isEditingFn := func() bool { return st.MessageEdits(threadID).Open.Get() == editor }
			ui.Show(isEditingFn, func() {
				theme.CardSurface(
					ui.Column().Key("umsg-edit-card-"+msgID).
						Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space12), mygostyle.Gap(theme.Space8)),
					theme.Palette{},
				).Style(mygostyle.Radius(theme.ModalRadius)).Children(func() {
					edits := st.MessageEdits(threadID)
					draft := edits.Draft(msgID)
					ta := ui.TextArea(draft.Text).Lines(2, 6).Label("Edit message").OnChange(func() { draft.Edited = true })
					theme.Prose.Apply(ta.Key("umsg-editor-" + msgID).Style(mygostyle.Width(mygostyle.Fill)))
					ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Justify(mygostyle.End), mygostyle.Gap(theme.Space6)).Children(func() {
						theme.Button("umsg-edit-cancel-"+msgID, theme.ButtonSpec{Variant: theme.ButtonGhost, Label: "Cancel"}).
							OnClick(func() {
								chat.CancelEdit(draft)
								edits.Open.Set(state.MessageEditor{})
							})
						type saveState struct{ can, saving bool }
						ui.DynamicOn(func() saveState { return saveState{chat.CanSave(draft), draft.Saving.Get()} }, func(now saveState) {
							theme.Button("umsg-edit-save-"+msgID, theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: chat.SaveEdit, Loading: now.saving, Disabled: !now.can}).
								OnClick(func() {
									chat.SaveDraft(st, threadRunCall(st), threadID, msgID)
									edits.Open.Set(state.MessageEditor{})
								})
						})
					})
				})
			}, func() {
				// Card bubble capped at 77% width, its bottom-right corner tucked
				// toward the speaker's side.
				ui.Column().Key("umsg-bubble-"+msgID).
					Style(
						mygostyle.MaxWidth(mygostyle.Percent(77)),
						mygostyle.Padding(theme.Space8, theme.Space16),
						mygostyle.Gap(theme.Space6),
						mygostyle.Background(func() mygostyle.Color {
							fill, _ := BubbleColors(pFn(), waitingFn())
							return fill
						}),
						mygostyle.BorderWidth(theme.HairlineWidth),
						mygostyle.BorderColor(func() mygostyle.Color {
							_, border := BubbleColors(pFn(), waitingFn())
							return border
						}),
						mygostyle.Radius(theme.ModalRadius, theme.ModalRadius, theme.Space6, theme.ModalRadius),
					).
					Children(func() {
						// Linked threads lead the message as chips that open them.
						ui.Dynamic(func() {
							m := msgFn()
							if m == nil {
								return
							}
							if refs, _ := protocol.SplitMessageLinkedThreads(m.Text); len(refs) > 0 {
								st.Track(state.DomainThreads)
								renderSentLinkedThreads(st, "umsg-link-"+msgID+"-", refs, pFn())
							}
						})
						bodyFn := func() string {
							m := msgFn()
							if m == nil {
								return ""
							}
							_, body := protocol.SplitMessageLinkedThreads(m.Text)
							return body
						}
						ui.Show(func() bool { return strings.TrimSpace(bodyFn()) != "" }, func() {
							chatMarkdown(ts, true, func(mdOpts *markdown.Options) {
								ts.mark(markdown.View(func() string {
									body := bodyFn()
									if ts != nil {
										return ts.UserMarkdown.Text(msgID, body)
									}
									return body
								}, mdOpts).Key("umsg-md-"+msgID).Style(mygostyle.Width(mygostyle.Fill)), msgID, chat.FindText)
							})
						})

						// Annotation cards, then image thumbnails, then chips for
						// the other attachments.
						ui.Dynamic(func() {
							sentThumbsRev.Get()
							sentCardsRev.Get()
							m := msgFn()
							if m == nil || len(m.Attachments) == 0 {
								return
							}
							p := pFn()
							var chips []protocol.Attachment
							thumbs := map[string]*ui.Bitmap{}
							cards := map[string]*annotate.Card{}
							var cardList []*annotate.Card
							for _, att := range m.Attachments {
								if isAnnotationAttachment(att) {
									if card, _ := sentAnnotationCard(c, st, att); card != nil {
										cards[att.ID] = card
										cardList = append(cardList, card)
									}
								}
							}
							cardImages := annotationImages(cardList)
							if len(cards) > 0 {
								ui.Column().Style(mygostyle.Gap(theme.Space6)).Children(func() {
									for _, att := range m.Attachments {
										card := cards[att.ID]
										if card == nil {
											continue
										}
										var thumb *ui.Bitmap
										var openImage func()
										for _, img := range m.Attachments {
											if isCardImage(*card, img.Filename) {
												thumb = sentAttachmentThumbCtx(c, st, img)
												openImage = func() { openSentAttachment(st, threadID, m.Attachments, img) }
											}
										}
										openKey := msgID + "/" + att.ID
										annotationCardView("umsg-ann-"+msgID+"-"+att.ID, *card,
											func() *ui.Bitmap { return thumb },
											openImage,
											func() bool { return ts != nil && ts.OpenAnnotation.Get() == openKey },
											pFn,
											func() {
												if ts == nil {
													return
												}
												if ts.OpenAnnotation.Peek() == openKey {
													ts.OpenAnnotation.Set("")
												} else {
													ts.OpenAnnotation.Set(openKey)
												}
											}, nil)
									}
								})
							}
							for _, att := range m.Attachments {
								if cards[att.ID] != nil || cardImages[att.Filename] {
									continue
								}
								if isAnnotationAttachment(att) {
									if _, failed := sentAnnotationCard(c, st, att); !failed {
										continue // still loading: no chip flashing first
									}
								}
								if thumb := sentAttachmentThumbCtx(c, st, att); thumb != nil || sentThumbLoading(att) {
									thumbs[att.ID] = thumb
								} else {
									chips = append(chips, att)
								}
							}
							if len(thumbs) > 0 {
								ui.Row().Style(mygostyle.Wrap(true), mygostyle.Gap(theme.Space6)).Children(func() {
									for _, att := range m.Attachments {
										if thumb, ok := thumbs[att.ID]; ok {
											renderSentAttachmentThumb("umsg-thumb-"+msgID+"-"+att.ID, att, thumb, tkFn,
												func() { openSentAttachment(st, threadID, m.Attachments, att) })
										}
									}
								})
							}
							if len(chips) > 0 {
								ui.Row().Style(mygostyle.Wrap(true), mygostyle.Gap(theme.Space6)).Children(func() {
									for _, att := range chips {
										a := att
										chip := theme.ButtonFrame("umsg-att-"+msgID+"-"+a.ID, theme.ButtonSecondary, theme.SizeCompact, false).
											Label(a.Filename)
										chip.OnClick(func() { openSentAttachment(st, threadID, m.Attachments, a) })
										chip.Children(func() {
											theme.Icon("doc.text", 12, p.TextMuted)
											ui.Text(a.Filename).Style(mygostyle.SingleLine(true))
										})
									}
								})
							}
						})
					})

				// Right-aligned strip below the bubble: actions, versions, time.
				ui.Row().Key("umsg-actions-"+msgID).
					Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space2)).
					Children(func() {
						ui.Show(offers(chat.Copy), func() {
							hoverReveal(ghostAction(
								"umsg-copy-"+msgID,
								"Copy your message",
								func() string {
									if ts != nil && ts.CopiedMsgID.Get() == msgID {
										return "Copied"
									}
									return string(chat.Copy)
								},
								"",
								func() mygostyle.Color {
									if ts != nil && ts.CopiedMsgID.Get() == msgID {
										return pFn().SuccessInk
									}
									return mygostyle.Color{}
								},
								func() {
									m := ui.Untrack(msgFn)
									if m == nil {
										return
									}
									c.Clipboard().SetText(m.Text)
									if ts != nil {
										ts.CopiedMsgID.Set(msgID)
									}
									st.PushToast(state.ToastSuccess, "Copied", "Message copied to clipboard.")
								},
							), revealFn)
						})

						if ui.Untrack(offers(chat.Edit)) {
							hoverReveal(ghostAction("umsg-edit-"+msgID, "Edit", string(chat.Edit), "", nil, func() {
								m := ui.Untrack(msgFn)
								if m == nil {
									return
								}
								chat.BeginEdit(st, threadID, *m)
								st.MessageEdits(threadID).Open.Set(state.MessageEditor{Pane: ts, MessageID: msgID})
							}), revealFn)
							ui.Show(func() bool {
								st.Track(state.DomainThreads)
								return offers(chat.Retry)()
							}, func() {
								hoverReveal(ghostAction("umsg-retry-"+msgID, "Retry", string(chat.Retry), "", nil, func() {
									retryMessage(st, threadID, msgID)
								}), revealFn)
							})
							hoverReveal(ghostAction("umsg-fork-"+msgID, "Fork from "+msgID, string(chat.Fork), "", nil, func() {
								forkThread(st, threadID, msgID)
							}), revealFn).Tooltip("Fork thread from this message")
						}

						// Branch version switcher < 1/2 >
						ui.Dynamic(func() {
							m := msgFn()
							if m == nil {
								return
							}
							activeVer, totalVersions := chat.Version(*m)
							if totalVersions <= 1 {
								return
							}
							p := pFn()
							versionStep := func(key string, action chat.Action, icon string, to int) {
								enabled := offers(action)()
								b := theme.Button(key+msgID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: icon, Tooltip: string(action), Disabled: !enabled})
								if enabled {
									b.OnClick(func() {
										chat.SwitchVersion(st, threadRunCall(st), threadID, msgID, to)
									})
								}
							}
							versionStep("ver-prev-", chat.PreviousVersion, "chevron.left", activeVer-1)
							theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("%d/%d", activeVer, totalVersions), p.TextMuted)).Style(mygostyle.SingleLine(true))
							versionStep("ver-next-", chat.NextVersion, "chevron.right", activeVer+1)
						})

						ui.Row().Style(mygostyle.Padding(0, 0, 0, theme.Space6), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space4)).Children(func() {
							WaitingClock(waitingFn, 12)
							renderRelativeTime("umsg-time-"+msgID, func() time.Time {
								if m := msgFn(); m != nil {
									return m.CreatedAt
								}
								return time.Time{}
							}, pFn)
						})
					})
			})
		})
}

func retryMessage(st *state.AppState, threadID, msgID string) {
	chat.RetryMessage(st, threadRunCall(st), threadID, msgID)
}

func retryFailedThread(st *state.AppState, cs *composerState, th *protocol.Thread, threadID string) {
	if st == nil || threadID == "" {
		return
	}
	if msgID := st.LastUserMessageID(threadID); msgID != "" {
		retryMessage(st, threadID, msgID)
		return
	}
	prompt := "Retry starting this session and report your status."
	if th != nil && th.Kind == protocol.ThreadKindCaptain {
		prompt = "Retry starting this Captain session and report your status."
	}
	// The retry prompt is not the user's draft: the composer's attachments
	// stay for the user's own message.
	postThreadMessage(st, cs, threadID, prompt, nil, false, false, "")
}

func deleteThread(st *state.AppState, th *protocol.Thread, threadID string, how protocol.ThreadDeleteParams) {
	if st == nil || threadID == "" {
		return
	}
	isCaptain := th != nil && th.Kind == protocol.ThreadKindCaptain
	title := ""
	if th != nil {
		title = th.Title
	}
	toastTitle := "Thread deleted"
	if isCaptain {
		toastTitle = "Captain deleted"
	}
	run := func(timeout time.Duration, work func(ctx context.Context) error, done func(err error)) {
		runBackendWithTimeout(st, timeout, work, done)
	}
	how.ID = threadID
	st.DeleteThreadAsAgreed(run, how, func(err error) {
		if err != nil {
			st.PushToast(state.ToastError, "Delete failed", err.Error())
			return
		}
		st.RemoveThread(threadID)
		st.PushToast(state.ToastInfo, toastTitle, title)
	})
}

func renderThreadErrorBanner(
	st *state.AppState,
	cs *composerState,
	threadID string,
) {
	c := ui.Current()
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}

	ui.Column().Key("chat-err-banner-"+threadID).
		Style(
			mygostyle.Width(mygostyle.Fill),
			mygostyle.Padding(theme.Space12),
			mygostyle.Gap(theme.Space6),
			mygostyle.Radius(theme.CardRadius),
			mygostyle.Background(func() mygostyle.Color { return pFn().DangerSoft }),
			mygostyle.NoShrink(true),
		).
		Children(func() {
			ui.Dynamic(func() {
				if st != nil {
					st.Track(state.DomainData, state.DomainThreads)
				}
				var th *protocol.Thread
				if st != nil {
					th, _ = st.FindThread(threadID)
				}
				p := pFn()
				isCaptain := th != nil && th.Kind == protocol.ThreadKindCaptain

				title := "Thread error"
				deleteLabel := "Delete Thread"
				if isCaptain {
					title = "Captain failed"
					deleteLabel = "Delete Captain"
				}

				errMsg := ""
				if st != nil && th != nil {
					errMsg = st.ThreadErrorMessage(*th)
				}
				detail := errMsg
				if detail == "" {
					detail = "The last run exited with an error."
				}
				hint := state.ErrorRecoveryHint(errMsg)
				needsModels := state.ErrorNeedsModelsSettings(errMsg)

				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8)).Children(func() {
					theme.Icon("exclamationmark.triangle", theme.IconControl, p.DangerInk).Style(mygostyle.NoShrink(true))
					theme.Label(theme.BodyStrong, title, p.DangerInk).Style(mygostyle.SingleLine(true))
				})
				ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space2), mygostyle.Padding(0, 0, 0, theme.IconControl+theme.Space8)).Children(func() {
					theme.Label(theme.Body, detail, p.Text)
					theme.Label(theme.Small, hint, p.TextSecondary)
				})

				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space4), mygostyle.Padding(theme.Space2, 0, 0, theme.IconControl)).Children(func() {
					theme.Button("chat-err-retry-"+threadID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "arrow.clockwise", Label: "Retry"}).
						OnClick(func() {
							retryFailedThread(st, cs, th, threadID)
						})
					if needsModels {
						theme.Button("chat-err-models-"+threadID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "gearshape", Label: "Models & Providers"}).
							OnClick(func() {
								st.Navigate(state.Route{Kind: state.RouteSettings, Section: "models"})
							})
					}
					theme.Button("chat-err-delete-"+threadID, theme.ButtonSpec{Variant: theme.ButtonDanger, Size: theme.SizeCompact, Icon: "trash", Label: deleteLabel}).
						OnClick(func() {
							deleteThread(st, th, threadID, protocol.ThreadDeleteParams{})
						})
				})
			})
		})
}

func messageAt(st *state.AppState, threadID string, msgIdx int) func() *protocol.Message {
	return func() *protocol.Message {
		if st == nil {
			return nil
		}
		st.TrackThreadMessages(threadID)
		msgs := st.MessagesFor(threadID)
		if msgIdx < 0 || msgIdx >= len(msgs) {
			return nil
		}
		m := msgs[msgIdx]
		return &m
	}
}

// renderAgentMessage shows a text of a reply, and below the last one what
// belongs to all of it.
func renderAgentMessage(
	st *state.AppState,
	ts *chatViewState,
	threadID, key string,
	msgIdx int,
	part func() timeline.Part,
	c *ui.Context,
) {
	msgFn := messageAt(st, threadID, msgIdx)
	initMsg := ui.Untrack(msgFn)
	if initMsg == nil {
		return
	}
	msgID := initMsg.ID
	text := func() string {
		if m := msgFn(); m != nil {
			return part().Text(*m)
		}
		return ""
	}
	mountedText := ui.Untrack(text)
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}

	// Flat, unboxed markdown with a quiet footer. The model and time stay;
	// the actions show while the message is hovered or holds the focus.
	hovered := ui.NewSignal(false)
	row := ui.Column().Key("row-" + key).OnHover(hovered.Set)
	revealFn := func() bool { return hovered.Get() || row.FocusWithin() }

	row.
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space8)).
		Children(func() {
			// Flat unboxed Markdown body. Stream parses incrementally as
			// deltas arrive and settles smoothly when streaming completes.
			ui.Show(func() bool { return strings.TrimSpace(text()) != "" }, func() {
				chatMarkdown(ts, false, func(mdOpts *markdown.Options) {
					ts.mark(markdown.Stream(
						text,
						func() bool {
							m := msgFn()
							return m == nil || m.Status != "streaming" || !part().Open() || text() == mountedText
						},
						mdOpts,
					).Key("md-"+key).Style(mygostyle.Width(mygostyle.Fill)), msgID, chat.FindReply(timelineEntry{Kind: entryAgentMessage, Part: ui.Untrack(part)}))
				})
			})

			ui.Show(func() bool { return part().End }, func() { renderAgentMessageEnd(st, ts, threadID, msgID, msgFn, pFn, revealFn, c) })
		})
}

// renderAgentMessageEnd shows what belongs to all of a reply: its files, its
// buttons, and once it is written, who wrote it and when.
func renderAgentMessageEnd(
	st *state.AppState,
	ts *chatViewState,
	threadID, msgID string,
	msgFn func() *protocol.Message,
	pFn func() theme.Palette,
	revealFn func() bool,
	c *ui.Context,
) {
	ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space8)).
		Children(func() {
			// Clickable file & PR chips extracted from message Parts
			ui.Dynamic(func() {
				m := msgFn()
				if m == nil {
					return
				}
				refChips := MessageFiles(*m)
				if len(refChips) == 0 {
					return
				}
				p := pFn()
				ui.Row().Key("amsg-chips-"+msgID).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Gap(theme.Space6)).Children(func() {
					for i, ref := range refChips {
						part, lbl := ref.Part, ref.Label
						chip := theme.ButtonFrame(fmt.Sprintf("amsg-chip-%s-%d", msgID, i), theme.ButtonSecondary, theme.SizeCompact, false).
							Label(lbl)
						chip.OnClick(func() {
							var tab state.PaneTab
							switch part.Type {
							case "diff_ref":
								st.OpenDiffs(threadID, part.Path)
								return
							case "drive_ref":
								tab = state.PaneTab{Kind: state.PaneDriveFile, Title: filepath.Base(lbl), ResourceID: part.VolumeID, Path: part.Path, Closable: true}
							default:
								tab = state.PaneTab{Kind: state.PaneFile, Title: filepath.Base(lbl), Path: part.Path, Closable: true}
							}
							if !panes.OpenImageFile(st, threadID, tab) {
								st.OpenPaneTab(threadID, "", tab)
							}
						})
						chip.Children(func() {
							theme.Icon(ref.Icon, 12, p.TextMuted)
							theme.Label(theme.Mono, lbl, p.TextSecondary).Style(mygostyle.SingleLine(true))
						})
					}
				})
			})

			// Buttons the agent attached to this reply.
			renderReplyActions(st, "amsg-actions-"+msgID, threadID, func() []protocol.ReplyAction {
				return st.ReplyActionsForMessage(threadID, msgID)
			})

			// Footer: whether it was stopped, the model and time, then the actions,
			// which show while the message is hovered or holds the focus.
			// Reasoning alone has none, and neither has a reply still being written.
			answered := func() bool {
				m := msgFn()
				return m != nil && timeline.HasAnswer(st, threadID, *m)
			}
			footed := func() bool {
				m := msgFn()
				return m != nil && !timeline.Writes(st, threadID, *m) && (m.Status == "aborted" || answered())
			}
			ui.Show(footed, func() {
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space2)).Children(func() {
					ui.Dynamic(func() {
						m := msgFn()
						if m == nil {
							return
						}
						p := pFn()
						ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8), mygostyle.Padding(0, theme.Space6, 0, 0)).Children(func() {
							if why := chat.StoppedLabel(*m); why != "" {
								theme.TonalChip(theme.ToneWarning, why)
							}
							if m.ModelID != "" && answered() {
								theme.Label(theme.SmallStrong, modelDisplayName(st, "", m.ModelID), p.TextMuted).Style(mygostyle.SingleLine(true))
							}
						})
					})
					renderRelativeTime("amsg-time-"+msgID, func() time.Time {
						if !answered() {
							return time.Time{}
						}
						return AgentMessageTime(st, threadID, msgFn())
					}, pFn)

					ui.Show(func() bool {
						m := msgFn()
						return m != nil && slices.Contains(chat.Actions(st, threadID, *m), chat.Copy)
					}, func() {
						copyFn := func() {
							m := ui.Untrack(msgFn)
							if m == nil {
								return
							}
							c.Clipboard().SetText(m.Text)
							if ts != nil {
								ts.CopiedMsgID.Set(msgID)
							}
							st.PushToast(state.ToastSuccess, "Copied", "Message copied to clipboard.")
						}
						ui.Show(func() bool { return ts != nil && ts.CopiedMsgID.Get() == msgID }, func() {
							hoverReveal(ghostAction("amsg-copy-"+msgID, "Copy message", "Copied", "checkmark", func() mygostyle.Color { return pFn().SuccessInk }, copyFn), revealFn)
						}, func() {
							hoverReveal(ghostAction("amsg-copy-"+msgID, "Copy message", string(chat.Copy), "doc.on.doc", nil, copyFn), revealFn)
						})
						hoverReveal(ghostAction("amsg-quote-"+msgID, "Add message to chat", string(chat.AddToChat), "text.quote", nil, func() {
							m := ui.Untrack(msgFn)
							if m == nil {
								return
							}
							st.AddToChat(threadID, m.Text)
						}), revealFn)
					})
				})
			})
		})
}

// renderRelativeTime shows how long ago atFn was, with the exact local time in
// its tooltip, and nothing while atFn is zero. The label updates in place, so
// a tick does not dismiss an open tooltip.
func renderRelativeTime(key string, atFn func() time.Time, pFn func() theme.Palette) {
	ui.Show(func() bool { return !atFn().IsZero() }, func() {
		theme.Tabular(theme.Readout.Apply(ui.Text(RelativeTime(atFn)))).Key(key).
			Tooltip(func() string { return ExactTime(atFn()) }).
			Style(
				mygostyle.TextColor(func() mygostyle.Color { return pFn().TextMuted }),
				mygostyle.Padding(0, theme.Space6, 0, 0),
				mygostyle.SingleLine(true),
			)
	})
}

// renderThinking is a thought: its first lines, which open to all of it.
func renderThinking(st *state.AppState, ts *chatViewState, threadID, key string, msgIdx int, part func() timeline.Part, c *ui.Context) {
	msgFn := messageAt(st, threadID, msgIdx)
	m := ui.Untrack(msgFn)
	if m == nil {
		return
	}
	name := chat.FindReply(timelineEntry{Kind: entryThinking, Part: ui.Untrack(part)})
	renderThought(ts, key, func() string {
		if m := msgFn(); m != nil {
			return part().Thinking(*m)
		}
		return ""
	}, func() theme.Palette {
		st.Track(state.DomainTheme)
		return threadPaletteCtx(c, st)
	}, m.ID, name)
}

func renderThought(ts *chatViewState, key string, text func() string, pFn func() theme.Palette, of, in string) {
	var open *ui.Signal[bool]
	if ts != nil {
		open = ts.reasonOpen(key)
	}
	isOpen := func() bool { return open != nil && open.Get() }
	flip := func() {
		if open != nil {
			open.Set(!open.Peek())
		}
	}
	hovered := ui.NewSignal(false)
	ui.Column().Key(key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space2)).Children(func() {
		fgFn := func() mygostyle.Color {
			p := pFn()
			if isOpen() || hovered.Get() {
				return p.AccentInk
			}
			return p.TextMuted
		}
		hdr := ui.ButtonBase().Key(key+"-toggle").
			Style(mygostyle.AlignSelf(mygostyle.Start), mygostyle.Height(theme.SizeCompact.Height()), mygostyle.Padding(0, theme.Space6, 0, 0), mygostyle.Gap(theme.Space4), mygostyle.Align(mygostyle.Center), mygostyle.Radius(theme.ControlRadius), mygostyle.Cursor(mygostyle.CursorPointer)).
			Label("Thinking").
			Expanded(isOpen).
			OnHover(hovered.Set).
			OnClick(flip)
		hdr.Children(func() {
			ui.Dynamic(func() {
				chev := "chevron.right"
				if isOpen() {
					chev = "chevron.down"
				}
				theme.Icon(chev, 10, fgFn())
			})
			theme.SmallStrong.Apply(ui.Text("Thinking")).Style(mygostyle.TextColor(fgFn), mygostyle.SingleLine(true))
		})
		ui.Column().
			Style(
				mygostyle.Width(mygostyle.Fill),
				mygostyle.Padding(theme.Space2, 0, theme.Space2, theme.Space12),
				mygostyle.BorderColor(func() mygostyle.Color {
					if isOpen() {
						return pFn().Accent.Alpha(0.42)
					}
					return pFn().BorderSubtle
				}),
				mygostyle.BorderWidth(mygostyle.Pad(0, 0, 0, theme.HairlineWidth).Logical()),
			).
			Children(func() {
				ui.Show(isOpen, func() {
					ts.mark(theme.Body.Apply(ui.Text(text)).Style(
						mygostyle.TextColor(func() mygostyle.Color { return pFn().TextSecondary }),
						mygostyle.LineHeight(1.5),
					), of, in)
				}, func() {
					shown := theme.Small.Apply(ui.Text(func() string { return chat.FirstLines(text()) })).OnClick(flip).Style(
						mygostyle.TextColor(func() mygostyle.Color { return pFn().TextMuted }),
						mygostyle.LineHeight(1.5),
						mygostyle.MaxLines(chat.ThoughtLines),
						mygostyle.Cursor(mygostyle.CursorPointer),
					)
					ui.Show(chat.HidesMore(text, shown), func() {
						ghostAction(key+"-all", chat.ShowAll, chat.ShowAll, "", nil, func() {
							flip()
							hdr.Focus(ui.FocusOptions{PreventScroll: true}) // This button goes.
						}).Style(mygostyle.AlignSelf(mygostyle.Start), mygostyle.Margin(0, 0, 0, -theme.Space8))
					})
				})
			})
	})
}

// renderTurnLine stands for what a finished turn did, and opens to it.
func renderTurnLine(st *state.AppState, ts *chatViewState, entry timelineEntry) {
	c := ui.Current()
	label := entry.Title
	if what, _ := timeline.TurnWork(entry); what != "" {
		label += " · " + what
	}
	isOpen := func() bool { return ts.Folds.Open(entry.Key) }
	ui.Column().Key(entry.Key).Style(mygostyle.Width(mygostyle.Fill)).Children(func() {
		disclosureLine(func() theme.Palette {
			st.Track(state.DomainTheme)
			return threadPaletteCtx(c, st)
		}, entry.Key, label, isOpen, func() {
			if list := ts.ListEl.Peek(); list != nil {
				list.HoldPlace()
			}
			ts.Folds.Set(entry.Key, !ui.Untrack(isOpen))
		}, func(p theme.Palette) (string, mygostyle.Color, mygostyle.Color, mygostyle.Color) {
			return "clock", p.TextMuted, mygostyle.Color{}, mygostyle.Transparent
		})
	})
}

// disclosureLine is a quiet button in the middle of a rule. look returns its
// icon with the color of that, the color of its text, or none for the usual one,
// and its fill at rest.
func disclosureLine(pFn func() theme.Palette, key, label string, isOpen func() bool, flip func(), look func(theme.Palette) (icon string, iconInk, ink, fill mygostyle.Color)) {
	ui.Row().Key(key+"-line").
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8)).
		Children(func() {
			rule := func() {
				ui.Box().Style(mygostyle.Height(theme.HairlineWidth), mygostyle.Grow(1), mygostyle.Background(func() mygostyle.Color { return pFn().BorderSubtle }))
			}
			rule()
			hovered := ui.NewSignal(false)
			hdr := ui.ButtonBase().Key(key+"-hdr").
				Style(
					mygostyle.Height(theme.SizeCompact.Height()),
					mygostyle.Padding(0, theme.Space8),
					mygostyle.MinWidth(0),
					mygostyle.Shrink(1),
					mygostyle.Radius(theme.ControlRadius),
					mygostyle.Align(mygostyle.Center),
					mygostyle.Gap(theme.Space6),
					mygostyle.Cursor(mygostyle.CursorPointer),
					mygostyle.Background(func() mygostyle.Color {
						p := pFn()
						_, _, _, fill := look(p)
						switch {
						case hovered.Get() && fill != mygostyle.Transparent:
							return p.Active
						case hovered.Get():
							return p.Hover
						}
						return fill
					}),
					theme.HoverFade,
				).
				Label(label).
				Expanded(isOpen).
				OnHover(hovered.Set).
				OnClick(flip)
			hdr.Children(func() {
				ui.Dynamic(func() {
					icon, ink, _, _ := look(pFn())
					theme.Icon(icon, 12, ink)
				})
				theme.Tabular(theme.Readout.Apply(ui.Text(label))).Style(mygostyle.TextColor(func() mygostyle.Color {
					p := pFn()
					if _, _, ink, _ := look(p); ink != (mygostyle.Color{}) {
						return ink
					}
					if hovered.Get() {
						return p.TextSecondary
					}
					return p.TextMuted
				}), mygostyle.SingleLine(true), mygostyle.MinWidth(0))
				ui.Dynamic(func() {
					chev := "chevron.right"
					if isOpen() {
						chev = "chevron.down"
					}
					theme.Icon(chev, 10, pFn().TextFaint)
				})
			})
			rule()
		})
}

func renderActivityCluster(
	st *state.AppState,
	ts *chatViewState,
	threadID, clusterKey string,
	items []protocol.TurnItem,
) {
	c := ui.Current()
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}
	stats := timeline.Stats(items)
	runningCount, failedCount, summary := stats.Running, stats.Failed, stats.Label()

	// Default collapsed; expand only when explicitly toggled by the user.
	var openSig *ui.Signal[bool]
	if ts != nil {
		openSig = ts.clusterOpen(clusterKey)
	}
	isOpen := func() bool { return openSig != nil && openSig.Get() }

	ui.Column().Key(clusterKey).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space8)).
		Children(func() {
			// A quiet centered summary that discloses the actions.
			disclosureLine(pFn, clusterKey, summary, isOpen, func() {
				if openSig != nil {
					openSig.Set(!openSig.Peek())
				}
			}, func(p theme.Palette) (string, mygostyle.Color, mygostyle.Color, mygostyle.Color) {
				switch {
				case runningCount > 0:
					return "terminal", p.AccentInk, p.AccentInk, p.AccentSoft
				case failedCount > 0:
					return "exclamationmark.triangle", p.DangerInk, p.DangerInk, mygostyle.Transparent
				case stats.Stopped > 0:
					return "stop.fill", p.TextMuted, mygostyle.Color{}, mygostyle.Transparent
				}
				return "checkmark", p.SuccessInk, mygostyle.Color{}, mygostyle.Transparent
			})

			ui.Show(isOpen, func() {
				ui.Column().Key(clusterKey + "-items").
					Style(mygostyle.Width(mygostyle.Fill)).
					Children(func() {
						// The rail runs from the first node to the last; each node
						// covers it with the panel color.
						if len(toolview.MergeTodos(items)) > 1 {
							half := theme.SizeDefault.Height() / 2
							ui.Box().
								Style(
									mygostyle.Position(mygostyle.Absolute),
									mygostyle.Left((toolRailWidth-theme.HairlineWidth)/2),
									mygostyle.Top(half),
									mygostyle.Bottom(half),
									mygostyle.Width(theme.HairlineWidth),
									mygostyle.Background(func() mygostyle.Color { return pFn().Border }),
								)
						}
						items := toolview.MergeTodos(items)
						names := panes.ToolNames(st, threadID)
						// The titles have names of threads, which change.
						ui.DynamicOn(func() string {
							st.Track(state.DomainThreads)
							var titles strings.Builder
							for _, item := range items {
								titles.WriteString(toolview.Of(item, "", names).Title + "\n")
							}
							return titles.String()
						}, func(string) {
							for i, item := range items {
								renderToolRow(st, ts, threadID, item, i == len(items)-1)
							}
						})
					})
			})
		})
}

// toolRailWidth is the gutter of an expanded tool cluster: a node per action
// on a vertical hairline.
const toolRailWidth float32 = 20

// toolLineShown is how many characters of a tool call's title or argument show
// at least in a narrow pane.
const toolLineShown = 24

// timelineEnd is the space under the last message.
const timelineEnd float32 = 48

func renderToolRow(st *state.AppState, ts *chatViewState, threadID string, item protocol.TurnItem, last bool) {
	c := ui.Current()
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}

	names := panes.ToolNames(st, threadID)
	view := toolview.Of(item, "", names)
	var openSig, rawSig, allSig, stepsSig *ui.Signal[bool]
	if ts != nil {
		openSig, rawSig, allSig, stepsSig = ts.toolOutOpen(item.ID), ts.toolOutOpen(item.ID+"/raw"), ts.toolOutOpen(item.ID+"/all"), ts.toolOutOpen(item.ID+"/steps")
	}
	isOn := func(sig *ui.Signal[bool]) func() bool { return func() bool { return sig != nil && sig.Get() } }
	flip := func(sig *ui.Signal[bool]) func() {
		return func() {
			if sig != nil {
				sig.Set(!sig.Peek())
			}
		}
	}
	isOpen := isOn(openSig)
	lineH := theme.SizeDefault.Height()

	ui.Row().Key("trow-"+item.ID).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Stretch), mygostyle.Gap(theme.Space8)).
		Children(func() {
			// The action's node on the rail.
			ui.Column().Style(mygostyle.Width(toolRailWidth), mygostyle.Align(mygostyle.Center), mygostyle.NoShrink(true)).Children(func() {
				ui.Row().
					Style(
						mygostyle.Width(theme.IconRow),
						mygostyle.Height(theme.IconRow),
						mygostyle.Margin((lineH-theme.IconRow)/2, 0),
						mygostyle.Align(mygostyle.Center),
						mygostyle.Justify(mygostyle.Center),
						mygostyle.Radius(theme.PillRadius),
						mygostyle.Background(func() mygostyle.Color { return pFn().Canvas }),
					).
					Children(func() {
						if item.Phase == protocol.TurnPhaseForming || item.Phase == protocol.TurnPhaseRunning {
							theme.Spinner(12, theme.Roles.AccentInk)
							return
						}
						col := theme.Roles.TextMuted
						if item.Phase == protocol.TurnPhaseFailed && timeline.Halted(item) == "" {
							col = theme.ToneSolid(theme.ToneDanger)
						}
						theme.Icon(view.Icon, theme.IconControl, col)
					})
			})

			body := ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Gap(theme.Space4))
			if !last {
				body.Style(mygostyle.Padding(0, 0, theme.Space2, 0))
			}
			body.Children(func() {
				hovered := ui.NewSignal(false)
				head := ui.ButtonBase().Key("trow-head-"+item.ID).
					Style(
						mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(lineH), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8),
						mygostyle.Padding(0, theme.Space8), mygostyle.Radius(theme.ControlRadius), mygostyle.Cursor(mygostyle.CursorPointer),
						mygostyle.Background(func() mygostyle.Color { return hoverFill(hovered.Get(), pFn()) }),
						theme.HoverFade,
					).
					Label(view.Title).
					Expanded(isOpen).
					OnHover(hovered.Set).
					OnClick(flip(openSig))
				head.Children(func() {
					// The text gives way; the time and how it failed keep their place.
					ui.Row().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0)).Children(func() {
						ts.find().MarkTitle(item.ID, view, func(s string) ui.Element { return theme.Label(theme.Body, s, theme.Roles.Text) })
					})
					if failure := timeline.ToolFailure(item); failure != "" {
						ui.Row().Style(mygostyle.NoShrink(true)).Children(func() { theme.TonalChip(theme.ToneDanger, failure) })
					}
					if how := timeline.Halted(item); how != "" {
						theme.Label(theme.Small, how, theme.Roles.TextMuted).Style(mygostyle.NoShrink(true))
					}
					if timeline.TookLong(item.DurationMs) {
						theme.Tabular(theme.Label(theme.Small, timeline.FormatDuration(item.DurationMs), theme.Roles.TextMuted)).
							Style(mygostyle.TextAlign(mygostyle.End), mygostyle.MinWidth(44), mygostyle.SingleLine(true), mygostyle.NoShrink(true))
					}
					ui.Dynamic(func() {
						chev := "chevron.right"
						if isOpen() {
							chev = "chevron.down"
						}
						theme.Icon(chev, 10, theme.Roles.TextFaint).Style(mygostyle.NoShrink(true))
					})
				})

				ts.find().Excerpt(item.ID, func(in string) int {
					if in == chat.FindTitle {
						return toolLineShown
					}
					return math.MaxInt // The opened call shows it.
				}, func(line func() string) ui.Element {
					return theme.Mono.Apply(ui.Text(line)).Style(mygostyle.TextColor(func() mygostyle.Color { return pFn().TextMuted }), mygostyle.SingleLine(true), mygostyle.Padding(0, theme.Space8))
				})
				ui.Show(isOpen, func() {
					chat.LoadToolInput(st, threadRunCall(st), threadID, item)
					ui.Column().Key("trow-body-"+item.ID).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space12), mygostyle.Padding(theme.Space2, theme.Space8, theme.Space8, theme.Space8)).Children(func() {
						ui.Show(isOn(rawSig), func() {
							renderToolRaw(st, threadID, item, pFn)
						}, func() {
							renderToolAsked(st, ts, threadID, item, names, pFn)
							renderSubagentSteps(st, ts, threadID, item, isOn(stepsSig), flip(stepsSig), pFn)
							renderToolResult(st, ts, threadID, item, names, isOn(allSig), flip(allSig), pFn)
						})
						renderToolActions(st, ts, threadID, item, view.Title, isOn(rawSig), flip(rawSig))
					})
				})
			})
		})
}

// toolWell is the code surface of an opened tool call.
func toolWell(pFn func() theme.Palette, content func()) {
	ui.Column().
		Style(
			mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space8, theme.Space12), mygostyle.Gap(theme.Space6), mygostyle.Radius(theme.CardRadius),
			mygostyle.Background(func() mygostyle.Color { return pFn().CodeBg }),
		).Children(content)
}

// toolLabelWidth is the column of the labels in an opened tool call.
const toolLabelWidth float32 = 112

func renderToolFields(ts *chatViewState, itemID string, fields []toolview.Field, result bool) {
	if len(fields) == 0 {
		return
	}
	ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space6)).Children(func() {
		for i, f := range fields {
			row := ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space12), mygostyle.Align(mygostyle.Start))
			row.Children(func() {
				theme.Label(theme.Small, f.Label, theme.Roles.TextMuted).Style(mygostyle.Width(toolLabelWidth), mygostyle.NoShrink(true))
				theme.Label(theme.Small, f.Value, theme.Roles.Text).Selectable().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0))
			})
			ts.mark(row, itemID, chat.FindField(fields, i, result))
		}
	})
}

func renderToolTodos(ts *chatViewState, itemID string, todos []toolview.Todo) {
	if len(todos) == 0 {
		return
	}
	ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space6)).Children(func() {
		for i, todo := range todos {
			sign, tint, ink := chat.TodoSign(todo.State)
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space8)).Label(chat.TodoLabel(todo)).Children(func() {
				theme.Icon(sign, theme.IconControl, tint).Style(mygostyle.NoShrink(true))
				ts.mark(theme.Label(theme.Small, todo.Text, ink).Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0)), itemID, chat.FindTodo(i))
			})
		}
	})
}

// renderToolAsked shows what an opened call was asked to do.
func renderToolAsked(st *state.AppState, ts *chatViewState, threadID string, item protocol.TurnItem, names toolview.Names, pFn func() theme.Palette) {
	ui.DynamicOn(func() string {
		st.Track(state.DomainData)
		return chat.ToolInput(st, threadID, item.ID)
	}, func(input string) {
		view := toolview.Of(item, input, names)
		if view.Command != "" {
			toolWell(pFn, func() {
				ts.mark(theme.Label(theme.Mono, view.Command, theme.Roles.Text).Selectable(), item.ID, chat.FindArgument)
			})
		}
		if view.Old != "" || view.New != "" {
			toolWell(pFn, func() {
				parts := toolview.Diff(view.Old, view.New)
				for i, part := range parts {
					ink := theme.Roles.TextSecondary
					switch part.Mark {
					case '-':
						ink = theme.Roles.DangerInk
					case '+':
						ink = theme.ToneInk(theme.ToneSuccess)
					}
					ts.mark(theme.Label(theme.Mono, part.Text, ink).Selectable(), item.ID, chat.FindEdit(parts, i))
				}
			})
		}
		renderToolTodos(ts, item.ID, view.Todos)
		renderToolFields(ts, item.ID, view.Fields, false)
	})
	if len(item.TouchedPaths) > 0 {
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Gap(theme.Space4)).Children(func() {
			for i, path := range item.TouchedPaths {
				chip := theme.ButtonFrame(fmt.Sprintf("trow-fp-%s-%d", item.ID, i), theme.ButtonGhost, theme.SizeCompact, false).
					Style(mygostyle.Background(func() mygostyle.Color { return pFn().Hover })).
					Label("Open " + path)
				chip.OnClick(func() {
					tab := state.PaneTab{Kind: state.PaneFile, Title: filepath.Base(path), Path: path, Closable: true}
					if !panes.OpenImageFile(st, threadID, tab) {
						st.OpenPaneTab(threadID, "", tab)
					}
				})
				chip.Children(func() {
					theme.Icon("doc.text", 12, theme.Roles.TextMuted)
					ts.mark(theme.Label(theme.Mono, panes.ShownPath(st, threadID, path), theme.Roles.TextSecondary).Style(mygostyle.SingleLine(true)), item.ID, chat.FindFile(i))
				})
			}
		})
	}
}

// renderSubagentSteps shows what the subagent that an opened call started wrote,
// thought and did.
func renderSubagentSteps(st *state.AppState, ts *chatViewState, threadID string, item protocol.TurnItem, showAll func() bool, flipAll func(), pFn func() theme.Palette) {
	steps := func() []protocol.TurnItem {
		steps, _ := chat.Steps(st, threadID, item.ID, showAll())
		return steps
	}
	left := func() int {
		_, left := chat.Steps(st, threadID, item.ID, true)
		return left
	}
	ui.Show(func() bool { return len(steps()) > 0 }, func() {
		ui.Column().Key("trow-steps-"+item.ID).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space6), mygostyle.Padding(theme.Space4, 0, 0, 0)).Children(func() {
			theme.Label(theme.SmallStrong, chat.SubagentSteps, theme.Roles.Text)
			ui.DynamicOn(func() string { return chat.EarlierSteps(left(), showAll()) }, func(label string) {
				if label != "" {
					ghostAction("trow-steps-all-"+item.ID, label, label, "", nil, flipAll)
				}
			})
			ui.For(steps, func(it protocol.TurnItem) string { return it.ID }, func(it protocol.TurnItem) {
				text := func() string { return it.OutputPreview }
				switch it.Kind {
				case protocol.TurnItemSubagentText:
					chatMarkdown(ts, false, func(o *markdown.Options) {
						ts.mark(markdown.View(it.OutputPreview, o).Style(mygostyle.Width(mygostyle.Fill)), it.ID, chat.FindText)
					})
				case protocol.TurnItemSubagentThought:
					renderThought(ts, "thinking-"+it.ID, text, pFn, it.ID, chat.FindThinking)
				default:
					renderToolRow(st, ts, threadID, it, true)
				}
			})
		})
	})
}

// renderToolResult shows what an opened call gave.
func renderToolResult(st *state.AppState, ts *chatViewState, threadID string, item protocol.TurnItem, names toolview.Names, showAll func() bool, flipAll func(), pFn func() theme.Palette) {
	ui.Dynamic(func() {
		st.Track(state.DomainData)
		st.TrackThreadMessages(threadID)
		if !chat.HasToolOutput(st, threadID, item) {
			return
		}
		fields, text, failed := chat.ToolResult(st, threadID, item, names)
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space6), mygostyle.Padding(theme.Space4, 0, 0, 0)).Children(func() {
			theme.Label(theme.SmallStrong, "Result", theme.Roles.Text)
			renderToolFields(ts, item.ID, fields, true)
			if text == "" && failed == "" && len(fields) > 0 {
				return
			}
			toolWell(pFn, func() {
				long := text
				if text == "" {
					long = failed // An error by itself can be as long as an output.
				}
				shown, left := toolview.Preview(long, item.Kind == protocol.TurnItemCommand)
				all := showAll()
				if all {
					shown = long
				}
				if text == "" {
					failed = shown
				} else {
					ts.mark(theme.Label(theme.Mono, shown, theme.Roles.TextSecondary).Selectable(), item.ID, chat.FindOutput)
				}
				if failed != "" {
					ink := theme.Roles.DangerInk
					if timeline.Halted(item) != "" {
						ink = theme.Roles.TextSecondary
					}
					ts.mark(theme.Label(theme.Mono, failed, ink).Selectable(), item.ID, chat.FindError)
				} else if text == "" {
					theme.Label(theme.Mono, chat.NoOutputYet, theme.Roles.TextMuted)
				}
				if left > 0 {
					label := fmt.Sprintf("Show %d more lines", left)
					if all {
						label = "Show less"
					}
					ghostAction("trow-all-"+item.ID, label, label, "", nil, flipAll)
				}
			})
		})
	})
}

// renderToolRaw shows a call as the hub has it.
func renderToolRaw(st *state.AppState, threadID string, item protocol.TurnItem, pFn func() theme.Palette) {
	ui.Dynamic(func() {
		st.Track(state.DomainData)
		st.TrackThreadMessages(threadID)
		toolWell(pFn, func() {
			for _, part := range chat.RawTool(st, threadID, item) {
				theme.Label(theme.Mono, part, theme.Roles.TextSecondary).Selectable()
			}
		})
	})
}

// renderToolActions is the last line of an opened call.
func renderToolActions(st *state.AppState, ts *chatViewState, threadID string, item protocol.TurnItem, title string, raw func() bool, flipRaw func()) {
	ui.Row().Key("trow-actions-"+item.ID).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space4)).Children(func() {
		ui.Row().Style(mygostyle.Grow(1)).Children(func() {
			if item.DurationMs > 0 && !timeline.TookLong(item.DurationMs) {
				theme.Label(theme.Small, "Took "+timeline.FormatDuration(item.DurationMs), ui.Untrack(theme.Current).TextMuted)
			}
		})
		ui.Dynamic(func() {
			st.Track(state.DomainData)
			st.TrackThreadMessages(threadID)
			if !chat.OffersFullOutput(st, threadID, item) {
				return
			}
			loading := ts != nil && ts.loadingFullOut(item.ID).Get()
			theme.Button("trow-loadfull-"+item.ID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: chat.LoadFullOutput, Loading: loading, Disabled: loading}).OnClick(func() {
				if ts != nil && !loading {
					chat.LoadToolOutput(st, threadRunCall(st), state.ItemKey{ThreadID: threadID, ItemID: item.ID}, ts.loadingFullOut(item.ID))
				}
			})
		})
		ui.DynamicOn(raw, func(raw bool) {
			label := chat.RawLabel(raw)
			ghostAction("trow-raw-"+item.ID, label+": "+title, label, "", nil, flipRaw)
		})
	})
}

var notifBellSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M12 6a4 4 0 0 0-8 0c0 3.5-1.5 5-1.5 5h11S12 9.5 12 6z"/><path d="M6.7 13a1.5 1.5 0 0 0 2.6 0"/></svg>`))

// renderNotificationCard renders a dedicated collapsible Crew / Agent
// Notification Card for protocol.TurnItemKindNotification items.
func renderNotificationCard(
	st *state.AppState,
	ts *chatViewState,
	key string,
	item protocol.TurnItem,
) {
	c := ui.Current()
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}
	data := state.ParseNotificationTurnItem(item)

	expandKey := item.ID
	if expandKey == "" {
		expandKey = key
	}
	var expandedSig *ui.Signal[bool]
	if ts != nil {
		expandedSig = ts.toolOutOpen(expandKey)
	}
	isExpanded := func() bool { return expandedSig != nil && expandedSig.Get() }

	tone := theme.ToneSuccess
	switch data.StatusKind {
	case "failed":
		tone = theme.ToneDanger
	case "needs_you":
		tone = theme.ToneWarning
	case "working":
		tone = theme.ToneInfo
	}

	theme.CardSurface(ui.Column().Key(key), theme.Palette{}).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space12), mygostyle.Gap(theme.Space6)).
		Children(func() {
			hdr := ui.ButtonBase().Key(key+"-toggle").
				Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.SpaceBetween), mygostyle.Gap(theme.Space8), mygostyle.Cursor(mygostyle.CursorPointer)).
				Label(data.Title).
				Expanded(isExpanded)
			hdr.OnClick(func() {
				if expandedSig != nil {
					expandedSig.Set(!expandedSig.Peek())
				}
			})
			hdr.Children(func() {
				ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8), mygostyle.Grow(1), mygostyle.MinWidth(0)).Children(func() {
					ui.Row().
						Style(
							mygostyle.Width(theme.SizeCompact.Height()),
							mygostyle.Height(theme.SizeCompact.Height()),
							mygostyle.Align(mygostyle.Center),
							mygostyle.Justify(mygostyle.Center),
							mygostyle.Radius(theme.ControlRadius),
							mygostyle.Background(func() mygostyle.Color { return pFn().Tone(tone).Soft }),
							mygostyle.NoShrink(true),
						).
						Children(func() {
							ui.Icon(notifBellSVG).Style(
								mygostyle.Width(theme.IconControl),
								mygostyle.Height(theme.IconControl),
								mygostyle.TextColor(func() mygostyle.Color { return pFn().Tone(tone).Ink }),
							)
						})
					ts.mark(theme.Label(theme.BodyStrong, data.Title, theme.Roles.Text).Style(mygostyle.SingleLine(true), mygostyle.Grow(1)), item.ID, chat.FindTitle)
				})
				ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space6), mygostyle.NoShrink(true)).Children(func() {
					theme.TonalChip(tone, data.StatusLabel)
					ui.Dynamic(func() {
						chev := "chevron.right"
						if isExpanded() {
							chev = "chevron.down"
						}
						theme.Icon(chev, 10, pFn().TextFaint)
					})
				})
			})

			ui.Show(isExpanded, func() {
				ui.Column().Key(key+"-body").
					Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space4, 0, 0, theme.SizeCompact.Height()+theme.Space8), mygostyle.Gap(theme.Space8)).
					Children(func() {
						chatMarkdown(ts, false, func(mdOpts *markdown.Options) {
							ts.mark(markdown.View(data.FullBody, mdOpts).Key(key+"-md").Style(mygostyle.Width(mygostyle.Fill)), item.ID, chat.FindText)
						})

						if data.Branch != "" || data.FromThreadID != "" {
							ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.SpaceBetween), mygostyle.Wrap(true), mygostyle.Gap(theme.Space8)).Children(func() {
								if data.Branch != "" {
									theme.Label(theme.Mono, "Branch: "+data.Branch, theme.Roles.TextMuted).Style(mygostyle.SingleLine(true))
								}
								hostplace.MarkCrew(st, data.FromThreadID)
								if data.FromThreadID != "" {
									targetID := data.FromThreadID
									theme.Button(key+"-open-crew", theme.ButtonSpec{
										Variant: theme.ButtonSecondary,
										Size:    theme.SizeCompact,
										Icon:    "bubble.left.and.bubble.right",
										Label:   "Open crew thread",
									}).OnClick(func() {
										st.OpenOrFocusThread(targetID)
									})
								}
							})
						}
					})
			}, func() {
				if data.Preview == "" && data.FromThreadID == "" {
					return
				}
				var previews *state.PlainPreviewCache
				if ts != nil {
					previews = &ts.NotifPreviews
				}
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8),
					mygostyle.Padding(0, 0, 0, theme.SizeCompact.Height()+theme.Space8)).Children(func() {
					theme.Label(theme.Small, previews.Text(expandKey, data.Preview), theme.Roles.TextSecondary).
						Style(mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.Shrink(1), mygostyle.MinWidth(0))
					hostplace.MarkCrew(st, data.FromThreadID)
				})
			})
		})
}

// renderDiffCard renders an inline DiffCard that jumps to the Diffs pane when clicked.
func renderDiffCard(st *state.AppState, threadID, key string, paths []string) {
	c := ui.Current()
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}
	primary := ""
	if len(paths) > 0 {
		primary = paths[0]
	}
	shown := func(file string) string {
		_ = st.Track(state.DomainThreads, state.DomainData)
		return panes.ShownPath(st, threadID, file)
	}

	hovered := ui.NewSignal(false)
	card := theme.CardButton(key).
		Style(
			mygostyle.Width(mygostyle.Fill),
			mygostyle.Padding(theme.Space6, theme.Space6, theme.Space6, theme.Space12),
			mygostyle.Gap(theme.Space4),
		).
		Label(func() string { return "Open diff for " + shown(primary) }).
		OnHover(hovered.Set)
	viewFgFn := func() mygostyle.Color {
		p := pFn()
		if hovered.Get() {
			return p.Text
		}
		return p.TextSecondary
	}
	card.OnClick(func() {
		st.OpenDiffs(threadID, primary)
	})
	card.Children(func() {
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space2)).Children(func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8)).Children(func() {
				theme.Icon("doc.on.doc", theme.IconControl, theme.Roles.TextMuted).Style(mygostyle.NoShrink(true))
				renderShownPath(func() string { return shown(primary) }, theme.Roles.Text, theme.Roles.TextMuted)
				ui.Row().
					Style(
						mygostyle.Height(theme.SizeCompact.Height()),
						mygostyle.Padding(0, theme.Space8),
						mygostyle.Radius(theme.ControlRadius),
						mygostyle.Align(mygostyle.Center),
						mygostyle.Gap(theme.Space4),
						mygostyle.NoShrink(true),
						mygostyle.Background(func() mygostyle.Color { return hoverFill(hovered.Get(), pFn()) }),
					).
					Children(func() {
						theme.SmallStrong.Apply(ui.Text("View diff")).Style(mygostyle.TextColor(viewFgFn), mygostyle.SingleLine(true))
						ui.Dynamic(func() {
							theme.Icon("chevron.right", 10, viewFgFn())
						})
					})
			})
			if len(paths) > 1 {
				ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space2), mygostyle.Padding(0, 0, theme.Space6, theme.IconControl+theme.Space8)).Children(func() {
					for _, file := range paths[1:] {
						renderShownPath(func() string { return shown(file) }, theme.Roles.TextSecondary, theme.Roles.TextMuted)
					}
				})
			}
		})
	})
}

// renderShownPath shows a file's name, and then its folder as far as it fits.
func renderShownPath(file func() string, name, folder theme.Role) {
	nameInk, _ := theme.Follow(name)
	folderInk, _ := theme.Follow(folder)
	ui.Row().Style(mygostyle.Grow(1), mygostyle.MinWidth(0), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8)).Children(func() {
		theme.Mono.Apply(ui.Text(func() string { return path.Base(file()) })).Style(mygostyle.TextColor(nameInk), mygostyle.SingleLine(true), mygostyle.MinWidth(0))
		ui.Show(func() bool { return strings.Contains(file(), "/") }, func() {
			theme.Mono.Apply(ui.Text(func() string { dir, _ := path.Split(file()); return dir })).
				Style(mygostyle.TextColor(folderInk), mygostyle.SingleLine(true), mygostyle.Basis(0), mygostyle.Grow(1), mygostyle.MinWidth(0))
		})
	})
}

// hoverFill is the ghost-control fill of a part that lights with its parent.
func hoverFill(hovered bool, p theme.Palette) mygostyle.Color {
	if hovered {
		return p.Hover
	}
	return mygostyle.Transparent
}

func renderWaitingMarker(key, title string, detail func() string, onCancel func()) {
	ui.Row().Key(key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space4, 0), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8)).
		Children(func() {
			theme.WorkingSign(title, detail, theme.Small.Spec().Size)
			if onCancel != nil {
				ghostAction(key+"-cancel", "Cancel active run", "Cancel", "", nil, onCancel)
			}
		})
}

// renderBackgroundMarker stands still, as the agent does until its work wakes
// it. The composer sends as in an idle thread, so the marker has the stop.
func renderBackgroundMarker(st *state.AppState, threadID, key string, onStop func()) {
	size := theme.Small.Spec().Size
	ui.Column().Key(key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space4, 0)).Children(func() {
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8)).Children(func() {
			theme.WaitingSign(state.BackgroundTitle, size)
			if onStop != nil {
				ghostAction(key+"-stop", "Stop waiting and end helper agents", "Stop", "", nil, onStop)
			}
		})
		chat.BackgroundList(st, threadID, func(name string, took func() string) {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8), mygostyle.Padding(theme.Space2, 0, theme.Space2, 16+theme.Space8)).Children(func() {
				theme.Label(theme.Small, name, theme.Roles.TextSecondary).Style(mygostyle.SingleLine(true), mygostyle.MinWidth(0))
				theme.Tabular(theme.Small.Apply(ui.Text(took))).Style(mygostyle.TextColor(func() mygostyle.Color { return theme.Current().TextFaint }), mygostyle.SingleLine(true), mygostyle.NoShrink(true))
			})
		})
	})
}

func renderSummaryCard(st *state.AppState, ts *chatViewState, key, title, detail, msgID string) {
	c := ui.Current()
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}
	var openSig *ui.Signal[bool]
	if ts != nil {
		openSig = ts.summaryOpen(key)
	}
	isOpen := func() bool { return openSig != nil && openSig.Get() }

	// A quiet centered divider that discloses the summary, if there is any.
	ui.Column().Key(key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space8)).
		Children(func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space12)).Children(func() {
				ui.Box().Style(mygostyle.Grow(1), mygostyle.Height(theme.HairlineWidth), mygostyle.Background(func() mygostyle.Color { return pFn().Hairline }))
				if detail == "" {
					ui.Row().Style(mygostyle.Height(theme.SizeCompact.Height()), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space6), mygostyle.NoShrink(true)).Children(func() {
						ui.Dynamic(func() { theme.Icon("arrow.down.right.and.arrow.up.left", 11, pFn().TextMuted) })
						theme.Small.Apply(ui.Text(title)).Style(mygostyle.TextColor(func() mygostyle.Color { return pFn().TextMuted }), mygostyle.SingleLine(true))
					})
					ui.Box().Style(mygostyle.Grow(1), mygostyle.Height(theme.HairlineWidth), mygostyle.Background(func() mygostyle.Color { return pFn().Hairline }))
					return
				}
				hovered := ui.NewSignal(false)
				fgFn := func() mygostyle.Color {
					p := pFn()
					if hovered.Get() {
						return p.TextSecondary
					}
					return p.TextMuted
				}
				row := ui.ButtonBase().Key(key+"-toggle").
					Style(
						mygostyle.Height(theme.SizeCompact.Height()),
						mygostyle.Padding(0, theme.Space8),
						mygostyle.Radius(theme.ControlRadius),
						mygostyle.Align(mygostyle.Center),
						mygostyle.Gap(theme.Space6),
						mygostyle.NoShrink(true),
						mygostyle.Cursor(mygostyle.CursorPointer),
						mygostyle.Background(func() mygostyle.Color {
							if hovered.Get() {
								return pFn().Hover
							}
							return mygostyle.Transparent
						}),
						theme.HoverFade,
					).
					Label(title).
					Expanded(isOpen).
					OnHover(hovered.Set)
				row.OnClick(func() {
					if openSig != nil {
						openSig.Set(!openSig.Peek())
					}
				})
				row.Children(func() {
					ui.Dynamic(func() {
						theme.Icon("arrow.down.right.and.arrow.up.left", 11, fgFn())
					})
					theme.Small.Apply(ui.Text(title)).Style(mygostyle.TextColor(fgFn), mygostyle.SingleLine(true))
					ui.Dynamic(func() {
						chev := "chevron.right"
						if isOpen() {
							chev = "chevron.down"
						}
						theme.Icon(chev, 10, pFn().TextFaint)
					})
				})
				ui.Box().Style(mygostyle.Grow(1), mygostyle.Height(theme.HairlineWidth), mygostyle.Background(func() mygostyle.Color { return pFn().Hairline }))
			})
			ui.Show(func() bool { return isOpen() && detail != "" }, func() {
				ui.Column().
					Style(
						mygostyle.Width(mygostyle.Fill),
						mygostyle.Padding(theme.Space2, 0, theme.Space2, theme.Space12),
						mygostyle.BorderColor(func() mygostyle.Color { return pFn().Border }),
						mygostyle.BorderWidth(mygostyle.Pad(0, 0, 0, theme.HairlineWidth).Logical()),
					).
					Children(func() {
						chatMarkdown(ts, true, func(o *markdown.Options) {
							ts.mark(markdown.View(detail, o).Key(key+"-md"), msgID, chat.FindText)
						})
					})
			})
		})
}

func renderErrorRow(st *state.AppState, ts *chatViewState, threadID, key string, msgIdx int, detail string) {
	c := ui.Current()
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}
	detail = strings.TrimSpace(detail)
	if detail == "" {
		detail = "An unexpected error occurred during this run."
	}
	msgIDFn := func() string {
		if st == nil || msgIdx < 0 {
			return ""
		}
		st.TrackThreadMessages(threadID)
		msgs := st.MessagesFor(threadID)
		if msgIdx >= len(msgs) {
			return ""
		}
		return msgs[msgIdx].ID
	}
	last := func() chat.TurnError { return chat.ErrorOfRow(st, threadID, msgIDFn()) }
	ui.Row().Key(key).
		Style(
			mygostyle.Width(mygostyle.Fill),
			mygostyle.Padding(theme.Space8, theme.Space8, theme.Space8, theme.Space12),
			mygostyle.Radius(theme.CardRadius),
			mygostyle.Background(func() mygostyle.Color { return pFn().DangerSoft }),
			mygostyle.Align(mygostyle.Center),
			mygostyle.Justify(mygostyle.SpaceBetween),
			mygostyle.Gap(theme.Space12),
		).
		Children(func() {
			ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8), mygostyle.Grow(1), mygostyle.MinWidth(0)).Children(func() {
				theme.Icon("exclamationmark.triangle", theme.IconControl, theme.Roles.DangerInk).Style(mygostyle.NoShrink(true))
				ui.Column().Style(mygostyle.Grow(1), mygostyle.Basis(0), mygostyle.MinWidth(0), mygostyle.Gap(theme.Space2)).Children(func() {
					ts.mark(theme.Label(theme.Body, detail, theme.Roles.DangerInk), ui.Untrack(msgIDFn), chat.FindError)
					ui.DynamicOn(last, func(e chat.TurnError) {
						if e.Unsaid {
							theme.Label(theme.Body, e.Why, theme.Roles.DangerInk)
						}
						if e.MessageID != "" {
							theme.Label(theme.Small, state.ErrorRecoveryHint(e.Why), theme.Roles.TextSecondary)
						}
					})
				})
			})
			ui.Show(func() bool { return state.ErrorNeedsModelsSettings(last().Why) }, func() {
				theme.Button(key+"-models", theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "gearshape", Label: "Models & Providers"}).
					OnClick(func() { st.Navigate(state.Route{Kind: state.RouteSettings, Section: "models"}) })
			})
			ui.Show(func() bool { return msgIDFn() != "" }, func() {
				theme.Button(key+"-retry", theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: "Retry"}).
					Disabled(func() bool { return !st.CanRetry(threadID) }).
					OnClick(func() {
						if mid := ui.Untrack(msgIDFn); mid != "" {
							retryMessage(st, threadID, mid)
						}
					})
			})
		})
}

func messageAttachments(threadID string, attachments []composerAttachment) ([]string, []protocol.Attachment) {
	now := time.Now()
	attIDs := make([]string, 0, len(attachments))
	var atts []protocol.Attachment
	for _, a := range attachments {
		att := a.file()
		att.ThreadID, att.CreatedAt = threadID, now
		attIDs = append(attIDs, a.ID)
		cacheSentThumb(a.ID, a.SHA256, a.Thumb)
		cacheSentCard(a.ID, a.SHA256, a.Card)
		atts = append(atts, att)
	}

	return attIDs, atts
}

// sendThreadMessage sends text with attachments, using cs for the model,
// permission and delivery settings. busyDelivery, "steer" or "queue", says how
// it reaches a running turn; "" goes by the setting. If the hub doesn't take
// it, it waits with the thread's unsent messages.
func sendThreadMessage(st *state.AppState, cs *composerState, threadID, text string, attachments []composerAttachment, isRunning bool, busyDelivery string) (kept bool) {
	return postThreadMessage(st, cs, threadID, text, attachments, isRunning, true, busyDelivery)
}

func postThreadMessage(st *state.AppState, cs *composerState, threadID, text string, attachments []composerAttachment, isRunning, giveBack bool, busyDelivery string) (kept bool) {
	if st == nil || threadID == "" {
		return false
	}
	params := threadSendParams(st, cs, threadID, busyDelivery)
	params.Text = text
	var atts []protocol.Attachment
	params.AttachmentIDs, atts = messageAttachments(threadID, attachments)
	return st.PostMessage(params, atts, isRunning, giveBack)
}

// sendUnsentAgain sends an unsent message once more, with what cs has now for
// the model, permission and delivery.
func sendUnsentAgain(st *state.AppState, cs *composerState, threadID, commandID string, isRunning bool) {
	st.SendUnsentAgain(threadSendParams(st, cs, threadID, ""), commandID, isRunning)
}

// threadSendParams is a message to threadID with cs's settings, still empty.
func threadSendParams(st *state.AppState, cs *composerState, threadID, busyDelivery string) protocol.MessageSendParams {
	params := protocol.MessageSendParams{
		ThreadID: threadID,
		Delivery: cmp.Or(busyDelivery, busyDeliveryFor(st, cs, threadID)),
	}
	if cs != nil {
		params.ProviderID = cs.ProviderID.Peek()
		params.ModelID = cs.ModelID.Peek()
		params.Effort = cs.Effort.Peek()
		params.Speed = cs.Speed.Peek()
	}
	return params
}
