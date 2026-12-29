package thread

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	mygostyle "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown/parser"

	"glitched-nova/internal/annotate"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/hostplace"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/mermaid"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/tile"
	"glitched-nova/internal/ui/visuals"
	"glitched-nova/internal/visual"
)

type timelineEntryKind uint8

const (
	entryUserMessage timelineEntryKind = iota
	entryCaptainBootstrap
	entryAgentMessage
	entryActivityCluster
	entryNotificationCard
	entryVisual
	entryEarlier // the button that loads the messages before the first one here
	entryImageGallery
	entryVisualError
	entryDiffCard
	entryWaitingMarker
	entrySummaryCard
	entryErrorRow
	entrySetupProgress
	entryReplyActions
)

type timelineEntry struct {
	Key        string
	Kind       timelineEntryKind
	MessageIdx int                 // index into st.ActiveMessages[threadID], or -1
	Items      []protocol.TurnItem // for entryActivityCluster / entryDiffCard / entryWaitingMarker / visuals
	Visual     state.VisualTurnData
	Visuals    []state.VisualTurnData
	DiffPaths  []string
	Title      string
	Detail     string
}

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
	LoadedFullOut     map[string]*ui.Signal[bool]
	LoadingFullOut    map[string]*ui.Signal[bool]
	EditingMsgID      *ui.Signal[string]
	EditDraft         *ui.Signal[string]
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
	NotifPreviews       state.PlainPreviewCache
	HistoryLoaded       bool
	HistoryLoading      bool
	CacheHistoryLoaded  bool
	HubCacheChecked     bool
	HubCacheLoading     bool
	HistoryHasMore      *ui.Signal[bool]
	HistoryError       string
	HistoryFailed      *ui.Signal[string] // why the messages can't be shown, once Nova gave up
	HistoryStale       bool               // read them again once the reading under way is done
	Closed             bool               // the view is gone: what it still reads may be older than what a new view of the thread read
	HistoryRetryAfter  time.Time
	HistoryFailures    int
	OlderLoading       *ui.Signal[bool]
	TocOpen            *ui.Signal[bool]
	TocTab             *ui.Signal[string]
	TocScrolledTo      string
	LastConn           state.ConnectionStatus
	VisualChrome       map[string]*visuals.ChromeState
	VisualWidgetStates map[string]*visuals.WidgetState
	VisualSpecs        map[string]*cachedWidgetSpec
	VisualSpecRev      *ui.Signal[uint64]
	VisualImages       *visuals.ImageCache
}

// historyRetryPause is how long a chat waits after its messages couldn't be
// loaded for the first time. It doubles.
var historyRetryPause = 2 * time.Second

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
		LoadedFullOut:      make(map[string]*ui.Signal[bool]),
		LoadingFullOut:     make(map[string]*ui.Signal[bool]),
		EditingMsgID:       ui.NewSignal(""),
		MarkdownRev:        ui.NewSignal(0),
		EditDraft:          ui.NewSignal(""),
		CopiedMsgID:        ui.NewSignal(""),
		OpenAnnotation:     ui.NewSignal(""),
		HistoryHasMore:     ui.NewSignal(false),
		HistoryFailed:      ui.NewSignal(""),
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

func (ts *chatViewState) loadedFullOut(key string) *ui.Signal[bool] {
	return boolSignalFromMap(&ts.LoadedFullOut, key)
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
	ui.OnCleanup(func() {
		ts.Closed = true
		if ts.VisualImages != nil {
			ts.VisualImages.Close()
		}
		for _, ws := range ts.VisualWidgetStates {
			ws.Close()
		}
	})
	cs := newComposerStateFor(st, threadID)
	restoreUnsentMessages(st, cs, threadID)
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
		if cs.Editor.Valid() && st.ConsumeComposerFocus(threadID) && len(st.PendingRequestsFor(threadID)) == 0 {
			cs.Editor.Focus()
		}
	}
	c.Post(applyRequestedComposerFocus)
	ui.Watch(func() uint64 {
		return st.Track(state.DomainData, state.DomainNav) + st.TrackThreadMessages(threadID)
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

	// Lazily load persisted thread history (messages, turn items, pending requests,
	// queued messages) from the daemon when opening a thread or reconnecting.
	// Never query the daemon for client-side pending launch placeholder IDs.
	isPending := state.IsPendingLaunchID(threadID)
	var maybeLoadHistory func()
	reloadHistory := func() {
		ts.HistoryStale = ts.HistoryLoading
		ts.HistoryLoaded = false
		ts.HistoryError = ""
		ts.HistoryFailures = 0
		ts.HistoryRetryAfter = time.Time{}
		maybeLoadHistory()
	}
	maybeLoadHistory = func() {
		if st.Connection == state.ConnConnected && ts.LastConn != state.ConnConnected {
			ts.HistoryLoaded = false
			ts.HubCacheChecked = false
			ts.HistoryError = ""
			ts.HistoryFailures = 0
			ts.HistoryRetryAfter = time.Time{}
		}
		ts.LastConn = st.Connection
		if threadID == "" || isPending || st.Backend == nil {
			return
		}
		cache, hasCache := st.Backend.(state.LocalHistoryCache)
		var localCachedSeq int64
		if hasCache && !ts.HistoryLoaded && !ts.CacheHistoryLoaded && len(st.ActiveMessages[threadID]) == 0 {
			ts.CacheHistoryLoaded = true
			if cached, ok := cache.LoadCachedMessages(protocol.MessageListParams{
				ThreadID: threadID,
				Limit:    200,
			}); ok {
				localCachedSeq = cached.HighSeq
				if len(cached.Messages) > 0 || len(cached.TurnItems) > 0 || len(cached.Requests) > 0 || len(cached.Queue) > 0 || len(cached.ReplyActions) > 0 {
					ts.HistoryHasMore.Set(cached.HasMore)
					st.ApplyMessageList(threadID, cached)
				}
			}
		}
		if st.Connection != state.ConnConnected {
			return
		}
		if st.ThreadBoatStatus(threadID).DeferReads {
			if hasCache && !ts.HistoryLoaded && !ts.HubCacheChecked && !ts.HubCacheLoading {
				ts.HubCacheLoading = true
				tid := threadID
				sinceSeq := localCachedSeq
				var loaded protocol.MessageListResult
				runBackend(st, func(ctx context.Context) error {
					res, err := cache.FetchHubCachedMessages(ctx, protocol.MessageListParams{
						ThreadID:  tid,
						Limit:     200,
						CacheOnly: true,
						SinceSeq:  sinceSeq,
					})
					if err != nil {
						return err
					}
					loaded = res
					return nil
				}, func(err error) {
					if ts.Closed {
						return
					}
					ts.HubCacheLoading = false
					ts.HubCacheChecked = true
					if err == nil && !ts.HistoryLoaded {
						if loaded.Unchanged && len(st.ActiveMessages[tid]) > 0 {
							if loaded.HasMore && len(st.ActiveMessages[tid]) <= 200 {
								ts.HistoryHasMore.Set(true)
							}
						} else if len(loaded.Messages) > 0 || len(loaded.TurnItems) > 0 || len(loaded.Requests) > 0 || len(loaded.Queue) > 0 || len(loaded.ReplyActions) > 0 {
							ts.HistoryHasMore.Set(loaded.HasMore)
							st.ApplyMessageList(tid, loaded)
						}
					}
				})
			}
			return
		}
		if ts.HistoryLoaded || ts.HistoryLoading || ts.HistoryFailures >= 3 ||
			(!ts.HistoryRetryAfter.IsZero() && time.Now().Before(ts.HistoryRetryAfter)) {
			return
		}
		ts.HistoryLoading = true
		tid := threadID
		var loaded protocol.MessageListResult
		runBackend(st, func(ctx context.Context) error {
			res, err := st.Backend.ListMessages(ctx, protocol.MessageListParams{
				ThreadID: tid,
				Limit:    200,
			})
			if err != nil {
				return err
			}
			loaded = res
			return nil
		}, func(err error) {
			if ts.Closed {
				return
			}
			ts.HistoryLoading = false
			if err == nil {
				ts.HistoryLoaded = true
				ts.HistoryError = ""
				ts.HistoryFailures = 0
				ts.HistoryRetryAfter = time.Time{}
				ts.HistoryFailed.Set("")
				if loaded.Unchanged && len(st.ActiveMessages[tid]) > 0 {
					if loaded.HasMore && len(st.ActiveMessages[tid]) <= 200 {
						ts.HistoryHasMore.Set(true)
					}
				} else {
					if msgs := st.ActiveMessages[tid]; !(loaded.HasMore && len(msgs) > 0 && len(loaded.Messages) > 0 && msgs[0].CreatedAt.Before(loaded.Messages[0].CreatedAt)) {
						// Else older pages are here already, and know if there's more.
						ts.HistoryHasMore.Set(loaded.HasMore)
					}
					st.ApplyMessageList(tid, loaded)
				}
				hydrateThreadVisualsAsync(st, tid)
				if ts.HistoryStale {
					reloadHistory()
				}
			} else if errors.Is(err, state.ErrBackendUnavailable) {
				ts.HistoryLoaded = true
			} else {
				ts.HistoryFailures++
				ts.HistoryError = err.Error()
				backoff := min(historyRetryPause<<min(ts.HistoryFailures-1, 4), 30*time.Second)
				ts.HistoryRetryAfter = time.Now().Add(backoff)
				if ts.HistoryFailures >= 3 {
					ts.HistoryLoaded = true
					ts.HistoryFailed.Set(err.Error())
				}
			}
		})
	}
	c.Post(maybeLoadHistory)
	ui.Watch(func() uint64 {
		return st.Track(state.DomainData, state.DomainNav, state.DomainThreads, state.DomainConnection)
	}, func(_, _ uint64) {
		maybeLoadHistory()
	})
	// Pieces of a reply that the hub sent while the link was down don't come
	// again, so once events flow, or a piece turns out to be missing, the
	// messages are read again. The hub stores text a moment after it sends it.
	ui.Watch(func() [2]uint64 {
		st.Track(state.DomainConnection)
		st.TrackThreadMessages(threadID)
		return [2]uint64{st.TextGaps(threadID), st.EventStreamSeq}
	}, func(now, before [2]uint64) {
		if isPending || now == before {
			return
		}
		c.After(200*time.Millisecond, reloadHistory)
	})

	isRunningFn := func() bool {
		st.Track(state.DomainThreads)
		th, ok := st.FindThread(threadID)
		return ok && th != nil && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "")
	}
	type timelineThreadMeta struct {
		status        protocol.ThreadStatus
		activeRunID   string
		providerID    string
		modelID       string
		modelName     string
		pendingLaunch bool
	}
	threadMetaMemo := ui.NewMemo(func() timelineThreadMeta {
		st.Track(state.DomainThreads, state.DomainData)
		th, _ := st.FindThread(threadID)
		m := timelineThreadMeta{
			pendingLaunch: st.PendingLaunch(threadID) != nil,
		}
		if th != nil {
			m.status = th.Status
			m.activeRunID = th.ActiveRunID
			m.providerID = th.ProviderID
			m.modelID = th.ModelID
			if th.Status == protocol.ThreadStatusWorking {
				m.modelName = modelDisplayName(st, th.ProviderID, th.ModelID)
			}
		}
		return m
	})
	entriesMemo := ui.NewMemoFunc(func() []timelineEntry {
		st.TrackThreadMessages(threadID)
		_ = threadMetaMemo.Get()
		th, _ := st.FindThread(threadID)
		entries := buildTimelineEntries(st, threadID, th)
		if ts.HistoryHasMore.Get() && len(entries) > 0 {
			entries = slices.Insert(entries, 0, timelineEntry{Kind: entryEarlier, Key: "earlier", MessageIdx: -1})
		}
		return entries
	}, nil)
	entriesFn := entriesMemo.Get

	stopActiveRun := func() {
		runID, status := "", protocol.ThreadStatus("")
		if th, ok := st.FindThread(threadID); ok && th != nil {
			runID, status = th.ActiveRunID, th.Status
			th.Status = protocol.ThreadStatusIdle
			th.ActiveRunID = ""
			st.Touch(state.DomainThreads)
		}
		runBackend(st, func(ctx context.Context) error {
			return st.Backend.StopThread(ctx, protocol.ThreadStopParams{ThreadID: threadID})
		}, func(err error) {
			if err == nil || errors.Is(err, state.ErrBackendUnavailable) {
				return
			}
			// It works on, and must not look stopped.
			if th, ok := st.FindThread(threadID); ok && th != nil && th.ActiveRunID == "" && runID != "" {
				th.Status, th.ActiveRunID = status, runID
				st.Touch(state.DomainThreads)
			}
			st.PushToast(state.ToastError, "The thread couldn't be stopped", err.Error())
		})
	}

	compactThread := func() {
		st.PushToast(state.ToastInfo, "Compacting the context", "The agent summarizes earlier turns. This may take a few minutes.")
		runBackend(st, func(ctx context.Context) error {
			return st.Backend.Call(ctx, protocol.MethodThreadCompact, protocol.ThreadCompactParams{
				ThreadID: threadID,
			}, nil)
		}, func(err error) {
			if err != nil {
				st.PushToast(state.ToastError, "The context wasn't compacted", err.Error())
				return
			}
			reloadHistory()
			st.PushToast(state.ToastInfo, "Context compacted", "Earlier turns summarized.")
		})
	}

	forkCurrentThread := func() {
		forkThread(st, threadID, "")
	}

	rollbackCurrentThread := func(checkpointID string) {
		rollbackThread(st, threadID, checkpointID, func() {
			ts.HistoryLoaded = false
			ts.HistoryError = ""
			ts.HistoryFailures = 0
			ts.HistoryRetryAfter = time.Time{}
		})
	}

	root.Children(func() {
		// Drawn last, over the whole view.
		defer renderThreadDropOverlay("chat-link-drop-"+threadID, cs, pFn)
		// The thread header sits on the panel; the timeline scrolls under it.

		// 0. Compact thread action header (title, Boat VM status, plan mode badge, Fork & Rollback actions)
		renderThreadActionHeader(st, cs, threadID, forkCurrentThread, func() {
			rollbackCurrentThread("")
		})
		renderBoatSleepBanner(st, threadID, func() bool { return len(entriesFn()) > 0 })

		// 1. Timeline area (virtualized List + scroll-edge fade + right-edge message TOC rail + floating Jump to latest pill)
		timelineWrap := ui.Row().Key("chat-tl-wrap-"+threadID).
			Style(mygostyle.Grow(1), mygostyle.Width(mygostyle.Fill), mygostyle.Overflow(mygostyle.Clip))

		timelineWrap.Children(func() {
			listBox := ui.Column().Key("chat-tl-col-"+threadID).
				Style(mygostyle.Grow(1), mygostyle.Height(mygostyle.Fill), mygostyle.Overflow(mygostyle.Clip))

			listBox.Children(func() {
				ui.Show(func() bool { return len(entriesFn()) == 0 }, func() {
					ui.Dynamic(func() {
						st.Track(state.DomainThreads)
						title := "Start the conversation"
						if th, ok := st.FindThread(threadID); ok && th != nil && th.Title != "" {
							title = th.Title
						}
						st.Track(state.DomainData)
						boat := st.ThreadBoatStatus(threadID)
						if boat.DeferReads && boat.Detail != "" {
							heading := boat.Label
							if heading == "" {
								heading = title
							}
							var wakeAction func()
							if boat.CanWake || boat.CanConnect {
								th, _ := st.FindThread(threadID)
								hostID := ""
								if th != nil {
									hostID = th.HostID
								}
								btnLabel := "Wake machine"
								if boat.CanConnect {
									btnLabel = "Reconnect"
								}
								wakeAction = func() {
									theme.Button("chat-empty-boat-wake-"+threadID, theme.ButtonSpec{
										Variant: theme.ButtonSecondary,
										Label:   btnLabel,
									}).OnClick(func() {
										wakeBoatHost(st, hostID)
									})
								}
							}
							theme.EmptyState(boat.Icon(), heading, boat.Detail, wakeAction)
						} else if why := ts.HistoryFailed.Get(); why != "" {
							theme.EmptyState("exclamationmark.triangle", "The messages couldn't be loaded", why, func() {
								theme.Button("chat-history-retry-"+threadID, theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: "Try Again"}).
									OnClick(func() {
										ts.HistoryFailed.Set("")
										reloadHistory()
									})
							})
						} else {
							theme.EmptyState("bubble.left.and.bubble.right", title, "Send a prompt below or type / for commands and @ to reference files.", nil)
						}
					})
				}, func() {
					list := ui.List(entriesFn, func(e timelineEntry) string { return e.Key }, func(entry timelineEntry, _ ui.ListRow) {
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
										renderTimelineRow(st, ts, threadID, entry, stopActiveRun, c)
									})
							})
					}).
						FollowEnd().
						FollowAnimation(ui.Smooth)
					list.Key("chat-list-"+threadID).
						TrackScroll(ts.Scroll).
						Style(mygostyle.Grow(1), mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space16, theme.Space24, 48, theme.Space24), mygostyle.Gap(theme.Space16))
					ts.ListEl.Set(list)
					ui.Effect(func() {
						st.Track(state.DomainNav)
						st.TrackThreadMessages(threadID)
						jumpID := st.PendingMessageJumpFor(threadID)
						if jumpID == "" {
							return
						}
						entries := entriesFn()
						msgs := st.MessagesFor(threadID)
						for idx, entry := range entries {
							if entry.MessageIdx >= 0 && entry.MessageIdx < len(msgs) && msgs[entry.MessageIdx].ID == jumpID {
								st.ClearPendingMessageJump(threadID)
								targetIdx := idx
								c.Post(func() {
									ts.FollowEnd.Set(false)
									if l := ts.ListEl.Peek(); l != nil {
										l.ScrollTo(targetIdx, mygostyle.Start)
									}
								})
								return
							}
						}
						if ts.OlderLoading.Get() || !ts.HistoryLoaded {
							return
						}
						more := ts.HistoryHasMore.Get()
						c.Post(func() {
							if st.PendingMessageJumpFor(threadID) != jumpID {
								return
							}
							if more {
								loadOlderThreadHistory(st, ts, threadID)
								return
							}
							// Not kept for later: the chat would jump while
							// something else is read.
							st.ClearPendingMessageJump(threadID)
							st.PushToast(state.ToastInfo, "Message not found", "It isn't in this conversation any more, or another version of it is shown.")
						})
					})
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
							pill.OnClick(func() {
								ts.FollowEnd.Set(true)
								if l := ts.ListEl.Peek(); l != nil {
									l.ScrollToEnd()
								}
							})
							pill.Children(func() {
								theme.Icon("arrow.down", 12, ui.Untrack(pFn).TextSecondary)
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
						return ok && th != nil && th.Status == protocol.ThreadStatusError && st.PendingLaunch(threadID) == nil
					}, func() {
						renderThreadErrorBanner(st, cs, threadID)
					})
					ui.Show(func() bool {
						st.Track(state.DomainData, state.DomainThreads)
						return st.PendingLaunch(threadID) == nil
					}, func() {
						renderRateLimitBanner(st, threadID)
						renderSandboxGitHubBanner(st, threadID)
					})
					renderTakeoverStack(st, threadID, cs.typing, func(ts *takeoverUIState) { cs.takeovers = ts })
					renderMessageQueue(st, threadID)

					submitAs := func(text, delivery string) {
						if st.PendingLaunch(threadID) != nil {
							return
						}
						sendThreadMessage(st, cs, threadID, text, cs.Attachments.Peek(), ui.Untrack(isRunningFn), delivery)
						ts.FollowEnd.Set(true)
						if l := ts.ListEl.Peek(); l != nil {
							l.ScrollToEnd()
						}
					}
					renderComposer(st, cs, composerOptions{
						KeyPrefix: "chat-" + threadID,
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
							if pl.Failed {
								return "Setup failed — retry or dismiss above"
							}
							return "Setting up environment…"
						},
						OnSubmit:   func(text string) { submitAs(text, "") },
						OnSubmitAs: submitAs,
						OnStop:     stopActiveRun,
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
			if th, ok := st.FindThread(threadID); ok && th != nil && th.PermissionMode == protocol.PermissionPlan {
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
							theme.Lamp(mygostyle.Palette.Warning).Tooltip("Waiting for you")
						case protocol.ThreadStatusError:
							theme.Lamp(mygostyle.Palette.Danger).Tooltip("Run failed")
						case protocol.ThreadStatusWorking:
							theme.Activity(16, true)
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
						Tooltip("Rollback workspace to latest checkpoint (/rollback)")
				})
			}
		})
	hairlineDivider(st)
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
			m.Item("Rename…").OnClick(rename)
		})
		el.OnPointer(func(ev ui.PointerEvent) {
			if ev.Kind == ui.PointerPress && ev.Button == 0 && ev.Clicks == 2 {
				rename()
			}
		})
	})
}

// chatMarkdown makes a Markdown view with ts's options, the user bubble's
// when user is set, anew whenever new custom colors remake the options.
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
			m.Item("Add to chat").OnClick(func() {
				md, _ := selection()
				st.AddToChat(threadID, md)
			})
		},
		CodeLink: func(code string) (string, bool) {
			if ref, ok := state.ParseThreadLink(code); ok {
				return "thread:" + ref, true
			}
			if id, ok := st.ResolveKnownThreadRef(code); ok {
				return "thread:" + id, true
			}
			if state.LooksLikeFilePath(code) {
				return "file:" + code, true
			}
			return "", false
		},
		Resolve: func(in parser.Inline) (string, bool) {
			if repo, num := in.Ref(); num > 0 {
				if repo != "" {
					return fmt.Sprintf("pr:%s#%d", repo, num), true
				}
				return fmt.Sprintf("pr:#%d", num), true
			}
			// Somebody named leads nowhere here, so the name is only text.
			return "", false
		},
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
			switch {
			case strings.HasPrefix(dest, "pr:"):
				ref := strings.TrimPrefix(dest, "pr:")
				st.OpenPaneTab(threadID, "", state.PaneTab{
					Kind:       state.PanePR,
					Title:      "PR " + ref,
					ResourceID: ref,
					Closable:   true,
				})
			case state.IsWebLink(dest):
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

// belongsToLiveWork reports whether an item pointing at an unloaded message or
// run plausibly belongs to current work rather than paginated-out history.
func belongsToLiveWork(it protocol.TurnItem, th *protocol.Thread, oldestMsg time.Time) bool {
	switch {
	case it.Phase == protocol.TurnPhaseForming || it.Phase == protocol.TurnPhaseRunning:
		return true
	case th != nil && th.ActiveRunID != "" && it.RunID == th.ActiveRunID:
		return true
	default:
		return !it.CreatedAt.Before(oldestMsg)
	}
}

// buildTimelineEntries merges messages, turn items (clustered + diff cards + waiting
// subagents), compaction summaries, and error rows into a deterministic virtual list.
func buildTimelineEntries(st *state.AppState, threadID string, th *protocol.Thread) []timelineEntry {
	msgs := st.MessagesFor(threadID)
	items := st.TurnItemsFor(threadID)

	// Index turn items by MessageID and RunID so tool clusters attach next to their turn.
	byMsg := make(map[string][]protocol.TurnItem)
	byRun := make(map[string][]protocol.TurnItem)
	// unlinkedItems carry no MessageID or RunID (e.g. a crew notification
	// queued while the thread was busy). danglingItems point at a message or
	// run that isn't loaded: history beyond the loaded page, or a live run
	// whose assistant message hasn't arrived yet.
	var unlinkedItems, danglingItems []protocol.TurnItem

	msgIDSet := make(map[string]bool, len(msgs))
	runLastMsg := make(map[string]string)
	var oldestMsg time.Time
	for _, m := range msgs {
		msgIDSet[m.ID] = true
		if oldestMsg.IsZero() || m.CreatedAt.Before(oldestMsg) {
			oldestMsg = m.CreatedAt
		}
		if m.Role == protocol.RoleAssistant && m.RunID != "" {
			runLastMsg[m.RunID] = m.ID
		}
	}

	for _, it := range items {
		switch {
		case it.MessageID != "" && msgIDSet[it.MessageID]:
			byMsg[it.MessageID] = append(byMsg[it.MessageID], it)
		case it.Kind == protocol.TurnItemKindNotification && it.MessageID == "" && it.RunID != "" && runLastMsg[it.RunID] != "":
			// A card steered into a run sits where it arrived; the hub starts
			// a new assistant message for any output after it.
			unlinkedItems = append(unlinkedItems, it)
		case it.RunID != "" && runLastMsg[it.RunID] != "":
			byRun[runLastMsg[it.RunID]] = append(byRun[runLastMsg[it.RunID]], it)
		case it.MessageID == "" && it.RunID == "":
			unlinkedItems = append(unlinkedItems, it)
		case belongsToLiveWork(it, th, oldestMsg):
			danglingItems = append(danglingItems, it)
		}
		// Other dangling items belong to history older than the loaded page;
		// rendering them at the tail would pin stale cards below the latest message.
	}

	entries := make([]timelineEntry, 0, len(msgs)+len(items)+2)
	parsedVisuals, suppressedRetries := analyzeVisualTurnItems(st, items)

	appendItemsEntries := func(keySuffix string, group []protocol.TurnItem) {
		if len(group) == 0 {
			return
		}
		var clusterBuf []protocol.TurnItem
		var imageBuf []protocol.TurnItem
		var imageVisBuf []state.VisualTurnData
		clusterSeq := 0
		gallerySeq := 0
		flushCluster := func() {
			if len(clusterBuf) == 0 {
				return
			}
			key := "cluster-" + keySuffix
			if clusterSeq > 0 {
				key = fmt.Sprintf("cluster-%s-%d", keySuffix, clusterSeq)
			}
			if clusterBuf[0].ID != "" {
				key = "cluster-" + clusterBuf[0].ID
			}
			clusterSeq++
			entries = append(entries, timelineEntry{
				Key:        key,
				Kind:       entryActivityCluster,
				MessageIdx: -1,
				Items:      clusterBuf,
			})
			clusterBuf = nil
		}
		flushImages := func() {
			if len(imageBuf) == 0 {
				return
			}
			key := "gallery-" + keySuffix
			if gallerySeq > 0 {
				key = fmt.Sprintf("gallery-%s-%d", keySuffix, gallerySeq)
			}
			if imageBuf[0].ID != "" {
				key = "gallery-" + imageBuf[0].ID
			}
			gallerySeq++
			entries = append(entries, timelineEntry{
				Key:        key,
				Kind:       entryImageGallery,
				MessageIdx: -1,
				Items:      imageBuf,
				Visuals:    imageVisBuf,
			})
			imageBuf = nil
			imageVisBuf = nil
		}

		for idx, it := range group {
			if it.Kind == protocol.TurnItemKindNotification {
				flushCluster()
				flushImages()
				itemKey := it.ID
				if itemKey == "" {
					itemKey = fmt.Sprintf("%s-%d", keySuffix, idx)
				}
				entries = append(entries, timelineEntry{
					Key:        "notif-" + itemKey,
					Kind:       entryNotificationCard,
					MessageIdx: -1,
					Items:      []protocol.TurnItem{it},
				})
				continue
			}
			if len(parsedVisuals) > 0 {
				itemSuppressKey := turnItemSuppressKey(it)
				if vis, isVisual := parsedVisuals[itemSuppressKey]; isVisual {
					if suppressedRetries[itemSuppressKey] || isGroupRetrySuppressed(parsedVisuals, group, idx, vis) {
						continue
					}
					if it.Phase == protocol.TurnPhaseForming || it.Phase == protocol.TurnPhaseRunning {
						flushImages()
						clusterBuf = append(clusterBuf, it)
						continue
					}
					itemKey := it.ID
					if itemKey == "" {
						itemKey = fmt.Sprintf("%s-%d", keySuffix, idx)
					}
					if vis.Failed {
						flushCluster()
						flushImages()
						entries = append(entries, timelineEntry{
							Key:        "viserr-" + itemKey,
							Kind:       entryVisualError,
							MessageIdx: -1,
							Items:      []protocol.TurnItem{it},
							Visual:     vis,
						})
						continue
					}
					if vis.VisualKind == visual.KindImage {
						flushCluster()
						imageBuf = append(imageBuf, it)
						imageVisBuf = append(imageVisBuf, vis)
						continue
					}
					flushCluster()
					flushImages()
					entries = append(entries, timelineEntry{
						Key:        "visual-" + itemKey,
						Kind:       entryVisual,
						MessageIdx: -1,
						Items:      []protocol.TurnItem{it},
						Visual:     vis,
					})
					continue
				}
			}
			flushImages()
			clusterBuf = append(clusterBuf, it)
		}
		flushCluster()
		flushImages()

		// Emit inline DiffCard when any item is a file_edit with touched paths.
		var diffPaths []string
		for _, it := range group {
			if it.Kind == protocol.TurnItemFileEdit {
				for _, tp := range it.TouchedPaths {
					if tp != "" && !slices.Contains(diffPaths, tp) {
						diffPaths = append(diffPaths, tp)
					}
				}
				if len(it.TouchedPaths) == 0 && it.Title != "" {
					diffPaths = append(diffPaths, it.Title)
				}
			}
		}
		if len(diffPaths) > 0 {
			entries = append(entries, timelineEntry{
				Key:        "diffcard-" + keySuffix,
				Kind:       entryDiffCard,
				MessageIdx: -1,
				DiffPaths:  diffPaths,
			})
		}
		// Emit WaitingMarker for active subagents.
		for _, it := range group {
			if it.Kind == protocol.TurnItemSubagent && (it.Phase == protocol.TurnPhaseRunning || it.Phase == protocol.TurnPhaseForming) {
				title := it.Title
				if title == "" {
					title = "Subagent running"
				}
				entries = append(entries, timelineEntry{
					Key:        "wait-" + it.ID,
					Kind:       entryWaitingMarker,
					MessageIdx: -1,
					Items:      []protocol.TurnItem{it},
					Title:      title,
					Detail:     it.InputSummary,
				})
			}
		}
	}

	// Unlinked items go where they happened in time, not after every message,
	// so they don't pin themselves to the bottom of the chat. Items without a
	// timestamp keep the old place at the end, as do dangling items: placing
	// those by time would surface paginated-out history above the loaded chat.
	slices.SortStableFunc(unlinkedItems, func(a, b protocol.TurnItem) int {
		switch {
		case a.CreatedAt.IsZero() && b.CreatedAt.IsZero():
			return 0
		case a.CreatedAt.IsZero():
			return 1
		case b.CreatedAt.IsZero():
			return -1
		}
		return a.CreatedAt.Compare(b.CreatedAt)
	})
	nextOrphan := 0
	placeOrphansBefore := func(m protocol.Message) {
		start := nextOrphan
		for nextOrphan < len(unlinkedItems) && !unlinkedItems[nextOrphan].CreatedAt.IsZero() && unlinkedItems[nextOrphan].CreatedAt.Before(m.CreatedAt) {
			nextOrphan++
		}
		if nextOrphan > start {
			appendItemsEntries("orphan-"+m.ID, unlinkedItems[start:nextOrphan])
		}
	}

	hasStreamingAssistant := false
	for i, m := range msgs {
		if m.Role == protocol.RoleAssistant && m.Status == "streaming" {
			hasStreamingAssistant = true
		}
		placeOrphansBefore(m)

		// Attach tool items belonging to this assistant turn right before the response text.
		attached := append(slices.Clone(byMsg[m.ID]), byRun[m.ID]...)
		if len(attached) > 0 {
			appendItemsEntries(m.ID, attached)
		}

		switch {
		case isErrorMessage(m):
			entries = append(entries, timelineEntry{
				Key:        "err-" + m.ID,
				Kind:       entryErrorRow,
				MessageIdx: i,
				Detail:     errorMessageDetail(m),
			})
		case isCompactionMessage(m):
			entries = append(entries, timelineEntry{
				Key:        "summary-" + m.ID,
				Kind:       entrySummaryCard,
				MessageIdx: i,
				Title:      "Context compacted",
				Detail:     m.Text,
			})
		case state.IsCaptainBootstrapMessage(m):
			entries = append(entries, timelineEntry{
				Key:        "bootstrap-" + m.ID,
				Kind:       entryCaptainBootstrap,
				MessageIdx: i,
			})
		case m.Role == protocol.RoleUser:
			entries = append(entries, timelineEntry{
				Key:        "user-" + m.ID,
				Kind:       entryUserMessage,
				MessageIdx: i,
			})
		default:
			entries = append(entries, timelineEntry{
				Key:        "agent-" + m.ID,
				Kind:       entryAgentMessage,
				MessageIdx: i,
			})
			// Inline DiffCard for explicit diff_ref content parts on assistant messages.
			var partDiffs []string
			for _, pt := range m.Parts {
				if pt.Type == "diff_ref" && pt.Path != "" {
					partDiffs = append(partDiffs, pt.Path)
				}
			}
			if len(partDiffs) > 0 {
				entries = append(entries, timelineEntry{
					Key:        "partdiff-" + m.ID,
					Kind:       entryDiffCard,
					MessageIdx: i,
					DiffPaths:  partDiffs,
				})
			}
		}
	}

	if tail := slices.Concat(unlinkedItems[nextOrphan:], danglingItems); len(tail) > 0 {
		appendItemsEntries("orphan", tail)
	}
	entries = dedupeVisualEntries(entries)

	// Reply actions whose reply isn't loaded still show, at the end.
	if st != nil && len(st.UnattachedReplyActionsFor(threadID)) > 0 {
		entries = append(entries, timelineEntry{
			Key:        "reply-actions-" + threadID,
			Kind:       entryReplyActions,
			MessageIdx: -1,
		})
	}

	// Render the live Setup Progress Card right below the initial prompt while
	// this thread or Captain is still provisioning its environment.
	if st != nil && st.PendingLaunch(threadID) != nil {
		entries = append(entries, timelineEntry{
			Key:        "setup-progress-" + threadID,
			Kind:       entrySetupProgress,
			MessageIdx: -1,
		})
		return entries
	}

	// Show Glitched ShimmerText thinking row when thread is actively working without a streaming reply yet.
	if th != nil && th.Status == protocol.ThreadStatusWorking && !hasStreamingAssistant {
		entries = append(entries, timelineEntry{
			Key:        "wait-active-" + threadID,
			Kind:       entryWaitingMarker,
			MessageIdx: -1,
			Title:      "Thinking…",
			Detail:     modelDisplayName(st, th.ProviderID, th.ModelID),
		})
	}

	return entries
}

func isCompactionMessage(m protocol.Message) bool {
	if m.Role == protocol.RoleSystem {
		return true
	}
	for _, pt := range m.Parts {
		if pt.Type == "compact" {
			return true
		}
	}
	return false
}

func isErrorMessage(m protocol.Message) bool {
	if m.Status == "error" {
		return true
	}
	for _, pt := range m.Parts {
		if pt.Type == "error" {
			return true
		}
	}
	return false
}

func errorMessageDetail(m protocol.Message) string {
	if text := strings.TrimSpace(m.Text); text != "" {
		return text
	}
	for _, pt := range m.Parts {
		if pt.Type == "error" && strings.TrimSpace(pt.Text) != "" {
			return strings.TrimSpace(pt.Text)
		}
	}
	for _, pt := range m.Parts {
		if strings.TrimSpace(pt.Text) != "" {
			return strings.TrimSpace(pt.Text)
		}
	}
	return ""
}

func renderTimelineRow(
	st *state.AppState,
	ts *chatViewState,
	threadID string,
	entry timelineEntry,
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
					OnClick(func() { loadOlderThreadHistory(st, ts, threadID) })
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
			renderAgentMessage(st, ts, threadID, entry.MessageIdx, c)
		}
	case entryActivityCluster:
		renderActivityCluster(st, ts, threadID, entry.Key, entry.Items)
	case entryNotificationCard:
		if len(entry.Items) > 0 {
			renderNotificationCard(st, ts, entry.Key, entry.Items[0])
		}
	case entryVisual:
		renderVisualEntry(st, ts, threadID, entry)
	case entryImageGallery:
		renderImageGalleryEntry(st, ts, entry)
	case entryVisualError:
		renderVisualErrorRow(st, entry.Key, entry.Visual, nil)
	case entryDiffCard:
		renderDiffCard(st, threadID, entry.Key, entry.DiffPaths)
	case entryWaitingMarker:
		renderWaitingMarker(st, entry.Key, entry.Title, entry.Detail, onCancel)
	case entrySummaryCard:
		renderSummaryCard(st, ts, entry.Key, entry.Title, entry.Detail)
	case entryErrorRow:
		renderErrorRow(st, threadID, entry.Key, entry.MessageIdx, entry.Detail)
	case entrySetupProgress:
		renderSetupProgressCard(st, threadID)
	case entryReplyActions:
		renderReplyActions(st, entry.Key, threadID, func() []protocol.ReplyAction {
			return st.UnattachedReplyActionsFor(threadID)
		})
	}
}

func formatElapsedSetup(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	secs := int(d.Seconds())
	if secs < 60 {
		return fmt.Sprintf("%ds", secs)
	}
	mins := secs / 60
	rem := secs % 60
	return fmt.Sprintf("%dm %02ds", mins, rem)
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
			if pl.Failed {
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
					elapsedText = formatElapsedSetup(now.Sub(pl.StartedAt))
				} else {
					end := now
					for i := len(pl.Steps) - 1; i >= 0; i-- {
						if !pl.Steps[i].EndedAt.IsZero() {
							end = pl.Steps[i].EndedAt
							break
						}
					}
					elapsedText = formatElapsedSetup(end.Sub(pl.StartedAt))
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
										theme.Tabular(theme.Label(theme.Small, formatDurationMs(ms), p.TextFaint)).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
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
					theme.Button("setup-dismiss-"+pendingID, theme.ButtonSpec{Variant: theme.ButtonDanger, Size: theme.SizeCompact, Icon: "xmark", Label: "Dismiss"}).
						OnClick(func() {
							st.DismissPendingLaunch(pendingID)
						})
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
					body := strings.TrimSpace(m.Text)
					if body == "" {
						for _, pt := range m.Parts {
							if t := strings.TrimSpace(pt.Text); t != "" {
								body = t
								break
							}
						}
					}
					return body
				}
				ui.Show(func() bool { return bodyFn() != "" }, func() {
					theme.CardSurface(ui.Column().Key("cap-boot-body-"+key), theme.Palette{}).
						Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space12)).
						Children(func() {
							theme.Small.Apply(ui.Text(bodyFn)).Style(
								mygostyle.TextColor(func() mygostyle.Color { return pFn().TextSecondary }),
								mygostyle.LineHeight(1.5),
							)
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

	versionInfo := func() (activeVer, totalVersions int) {
		m := msgFn()
		if m == nil {
			return 0, 0
		}
		totalVersions = max(m.VersionCount, len(m.Versions))
		activeVer = m.ActiveVersion
		if totalVersions > 1 {
			if activeVer < 1 {
				activeVer = 1
			}
			if activeVer > totalVersions {
				activeVer = totalVersions
			}
		}
		return activeVer, totalVersions
	}

	// Right-aligned card bubble, its actions below. The time stays; the
	// actions show while the message is hovered or holds the focus.
	hovered := ui.NewSignal(false)
	msgCol := ui.Column().Key("umsg-" + msgID).OnHover(hovered.Set)
	revealFn := func() bool { return hovered.Get() || msgCol.FocusWithin() }

	msgCol.
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.End), mygostyle.Gap(theme.Space4)).
		Children(func() {
			isEditingFn := func() bool { return ts != nil && ts.EditingMsgID.Get() == msgID }
			ui.Show(isEditingFn, func() {
				theme.CardSurface(
					ui.Column().Key("umsg-edit-card-"+msgID).
						Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space12), mygostyle.Gap(theme.Space8)),
					theme.Palette{},
				).Style(mygostyle.Radius(theme.ModalRadius)).Children(func() {
					var draftSig *ui.Signal[string]
					if ts != nil {
						draftSig = ts.EditDraft
					} else {
						draftSig = ui.NewSignal("")
					}
					ta := ui.TextArea(draftSig).Lines(2, 6)
					theme.Prose.Apply(ta.Key("umsg-editor-" + msgID).Style(mygostyle.Width(mygostyle.Fill)))
					ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Justify(mygostyle.End), mygostyle.Gap(theme.Space6)).Children(func() {
						theme.Button("umsg-edit-cancel-"+msgID, theme.ButtonSpec{Variant: theme.ButtonGhost, Label: "Cancel"}).
							OnClick(func() {
								if ts != nil {
									ts.EditingMsgID.Set("")
									ts.EditDraft.Set("")
								}
							})
						theme.Button("umsg-edit-save-"+msgID, theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: "Save & Branch"}).
							OnClick(func() {
								draft := ""
								if ts != nil {
									draft = ts.EditDraft.Peek()
								}
								saveEditedMessage(st, threadID, msgIdx, strings.TrimSpace(draft))
								if ts != nil {
									ts.EditingMsgID.Set("")
									ts.EditDraft.Set("")
								}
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
							p := pFn()
							return p.Card.Mix(p.Accent, 0.094)
						}),
						mygostyle.BorderWidth(theme.HairlineWidth),
						mygostyle.BorderColor(func() mygostyle.Color {
							p := pFn()
							return p.Border.Mix(p.Accent.Alpha(0.38), 0.55)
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
								markdown.View(func() string {
									body := bodyFn()
									if ts != nil {
										return ts.UserMarkdown.Text(msgID, body)
									}
									return body
								}, mdOpts).Key("umsg-md-" + msgID).Style(mygostyle.Width(mygostyle.Fill))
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

				ui.Show(func() bool {
					m := msgFn()
					return m != nil && m.SteerPending
				}, func() {
					renderPendingSteer(st, threadID, msgID)
				})

				// Right-aligned strip below the bubble: actions, versions, time.
				ui.Row().Key("umsg-actions-"+msgID).
					Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space2)).
					Children(func() {
						ui.Show(func() bool {
							m := msgFn()
							return m != nil && strings.TrimSpace(m.Text) != ""
						}, func() {
							hoverReveal(ghostAction(
								"umsg-copy-"+msgID,
								"Copy your message",
								func() string {
									if ts != nil && ts.CopiedMsgID.Get() == msgID {
										return "Copied"
									}
									return "Copy"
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

						if !state.IsPendingLaunchID(threadID) {
							hoverReveal(ghostAction("umsg-edit-"+msgID, "Edit", "Edit", "", nil, func() {
								m := ui.Untrack(msgFn)
								if m == nil || ts == nil {
									return
								}
								ts.EditingMsgID.Set(msgID)
								ts.EditDraft.Set(m.Text)
							}), revealFn)
							hoverReveal(ghostAction("umsg-retry-"+msgID, "Retry", "Retry", "", nil, func() {
								retryMessage(st, threadID, msgID)
							}), revealFn)
							hoverReveal(ghostAction("umsg-fork-"+msgID, "Fork from "+msgID, "Fork here", "", nil, func() {
								forkThread(st, threadID, msgID)
							}), revealFn).Tooltip("Fork thread from this message")
						}

						// Branch version switcher < 1/2 >
						ui.Dynamic(func() {
							activeVer, totalVersions := versionInfo()
							if totalVersions <= 1 {
								return
							}
							p := pFn()
							versionStep := func(key, label, icon string, enabled bool, to int) {
								b := theme.Button(key+msgID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: icon, Tooltip: label, Disabled: !enabled})
								if enabled {
									b.OnClick(func() {
										switchMessageVersion(st, threadID, msgIdx, to)
									})
								}
							}
							versionStep("ver-prev-", "Previous version", "chevron.left", activeVer > 1, activeVer-1)
							theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("%d/%d", activeVer, totalVersions), p.TextMuted)).Style(mygostyle.SingleLine(true))
							versionStep("ver-next-", "Next version", "chevron.right", activeVer < totalVersions, activeVer+1)
						})

						ui.Row().Style(mygostyle.Padding(0, 0, 0, theme.Space6)).Children(func() {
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

func switchMessageVersion(st *state.AppState, threadID string, msgIdx, newVersion int) {
	msgs := st.ActiveMessages[threadID]
	if msgIdx < 0 || msgIdx >= len(msgs) {
		return
	}
	msg := &msgs[msgIdx]
	total := max(msg.VersionCount, len(msg.Versions))
	if newVersion < 1 || newVersion > total {
		return
	}
	prevMsg := *msg
	msg.ActiveVersion = newVersion
	for _, v := range msg.Versions {
		if v.Index == newVersion || v.Index == newVersion-1 {
			if v.Index == newVersion {
				msg.Text = v.Text
				break
			}
		}
	}
	// Fallback index lookup when Versions are 0-based or ordered cleanly.
	if len(msg.Versions) >= newVersion {
		matched := false
		for _, v := range msg.Versions {
			if v.Index == newVersion {
				msg.Text = v.Text
				matched = true
				break
			}
		}
		if !matched {
			msg.Text = msg.Versions[newVersion-1].Text
		}
	}
	msg.UpdatedAt = time.Now()
	st.ActiveMessages[threadID] = msgs
	st.Touch(state.DomainMessages)

	msgID := msg.ID
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodMessageSwitchVer, protocol.MessageSwitchVersionParams{
			ThreadID:  threadID,
			MessageID: msgID,
			Version:   newVersion,
		}, nil)
	}, func(err error) {
		if err == nil || errors.Is(err, state.ErrBackendUnavailable) {
			return
		}
		cur := st.ActiveMessages[threadID]
		if msgIdx < len(cur) && cur[msgIdx].ID == msgID {
			cur[msgIdx] = prevMsg
			st.ActiveMessages[threadID] = cur
			st.Touch(state.DomainMessages)
		}
		st.PushToast(state.ToastError, "Failed to switch version", err.Error())
	})
}

func saveEditedMessage(st *state.AppState, threadID string, msgIdx int, newText string) {
	if newText == "" {
		return
	}
	msgs := st.ActiveMessages[threadID]
	if msgIdx < 0 || msgIdx >= len(msgs) {
		return
	}
	msg := &msgs[msgIdx]
	prevMsg := *msg
	prevMsg.Versions = slices.Clone(msg.Versions)
	now := time.Now()
	if len(msg.Versions) == 0 {
		msg.Versions = []protocol.MessageVersion{
			{VersionID: "v1", Index: 1, Text: msg.Text, CreatedAt: msg.CreatedAt},
		}
	}
	nextVer := len(msg.Versions) + 1
	msg.Versions = append(msg.Versions, protocol.MessageVersion{
		VersionID: fmt.Sprintf("v%d", nextVer),
		Index:     nextVer,
		Text:      newText,
		CreatedAt: now,
	})
	msg.VersionCount = len(msg.Versions)
	msg.ActiveVersion = nextVer
	msg.Text = newText
	msg.UpdatedAt = now
	st.ActiveMessages[threadID] = msgs
	st.Touch(state.DomainMessages)

	msgID := msg.ID
	runBackendWithTimeout(st, st.MessageTimeout(threadID, 20*time.Second), func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodMessageEdit, protocol.MessageEditParams{
			ThreadID:  threadID,
			MessageID: msgID,
			Text:      newText,
		}, nil)
	}, func(err error) {
		if err == nil || errors.Is(err, state.ErrBackendUnavailable) {
			return
		}
		cur := st.ActiveMessages[threadID]
		if msgIdx < len(cur) && cur[msgIdx].ID == msgID {
			cur[msgIdx] = prevMsg
			st.ActiveMessages[threadID] = cur
			st.Touch(state.DomainMessages)
		}
		st.PushToast(state.ToastError, "Failed to edit message", err.Error())
	})
}

func retryMessage(st *state.AppState, threadID, msgID string) {
	prevStatus := protocol.ThreadStatusIdle
	if th, ok := st.FindThread(threadID); ok && th != nil {
		prevStatus = th.Status
	}
	delete(st.ThreadErrors, threadID)
	st.Touch(state.DomainData)
	st.SetThreadStatus(threadID, protocol.ThreadStatusWorking)
	st.PushToast(state.ToastInfo, "Retrying turn", "Regenerating assistant response.")
	runBackendWithTimeout(st, st.MessageTimeout(threadID, 20*time.Second), func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodMessageRetry, protocol.MessageRetryParams{
			ThreadID:  threadID,
			MessageID: msgID,
		}, nil)
	}, func(err error) {
		if err == nil || errors.Is(err, state.ErrBackendUnavailable) {
			return
		}
		if cur, ok := st.FindThread(threadID); ok && cur.Status == protocol.ThreadStatusWorking && cur.ActiveRunID == "" {
			st.SetThreadStatus(threadID, prevStatus)
		}
		if st.ThreadErrors == nil {
			st.ThreadErrors = make(map[string]string)
		}
		st.ThreadErrors[threadID] = err.Error()
		st.Touch(state.DomainData)
		st.PushToast(state.ToastError, "Retry failed", err.Error())
	})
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

func deleteFailedThread(st *state.AppState, th *protocol.Thread, threadID string) {
	if st == nil || threadID == "" {
		return
	}
	isCaptain := th != nil && th.Kind == protocol.ThreadKindCaptain
	title := ""
	if th != nil {
		title = th.Title
	}
	st.RemoveThread(threadID)
	toastTitle := "Thread deleted"
	if isCaptain {
		toastTitle = "Captain deleted"
	}
	st.PushToast(state.ToastInfo, toastTitle, title)
	runBackend(st, func(ctx context.Context) error {
		err := st.Backend.DeleteThread(ctx, threadID)
		if errors.Is(err, state.ErrBackendUnavailable) {
			err = st.Backend.Call(ctx, protocol.MethodThreadDelete, protocol.IDParams{ID: threadID}, nil)
		}
		return err
	}, func(err error) {
		if err != nil && !errors.Is(err, state.ErrBackendUnavailable) {
			st.PushToast(state.ToastError, "Delete failed", err.Error())
		}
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
							deleteFailedThread(st, th, threadID)
						})
				})
			})
		})
}

func renderAgentMessage(
	st *state.AppState,
	ts *chatViewState,
	threadID string,
	msgIdx int,
	c *ui.Context,
) {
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
	mountedText := initMsg.Text
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}

	// Flat, unboxed markdown with a quiet footer. The model and time stay;
	// the actions show while the message is hovered or holds the focus.
	hovered := ui.NewSignal(false)
	row := ui.Column().Key("amsg-" + msgID).OnHover(hovered.Set)
	revealFn := func() bool { return hovered.Get() || row.FocusWithin() }

	row.
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space8)).
		Children(func() {
			ui.Show(func() bool {
				m := msgFn()
				return m != nil && strings.TrimSpace(m.Reasoning) != ""
			}, func() {
				reasonKey := msgID
				if reasonKey == "" {
					reasonKey = "reasoning"
				}
				var openSig *ui.Signal[bool]
				if ts != nil {
					openSig = ts.reasonOpen(reasonKey)
				}
				renderThinking("amsg-reason-"+reasonKey, func() string {
					if m := msgFn(); m != nil {
						return m.Reasoning
					}
					return ""
				}, openSig, pFn)
			})

			// Flat unboxed Markdown body. Stream parses incrementally as
			// deltas arrive and settles smoothly when streaming completes.
			ui.Show(func() bool {
				m := msgFn()
				return m != nil && m.Text != ""
			}, func() {
				chatMarkdown(ts, false, func(mdOpts *markdown.Options) {
					markdown.Stream(
						func() string {
							if m := msgFn(); m != nil {
								return m.Text
							}
							return ""
						},
						func() bool {
							m := msgFn()
							if m == nil || m.Status != "streaming" {
								return true
							}
							return m.Text == mountedText
						},
						mdOpts,
					).Key("md-" + msgID).Style(mygostyle.Width(mygostyle.Fill))
				})
			})

			// Clickable file & PR chips extracted from message Parts
			ui.Dynamic(func() {
				m := msgFn()
				if m == nil {
					return
				}
				var refChips []protocol.ContentPart
				for _, pt := range m.Parts {
					if pt.Path != "" || pt.Type == "drive_ref" || pt.Type == "diff_ref" || pt.Type == "mention" {
						refChips = append(refChips, pt)
					}
				}
				if len(refChips) == 0 {
					return
				}
				p := pFn()
				ui.Row().Key("amsg-chips-"+msgID).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Gap(theme.Space6)).Children(func() {
					for i, pt := range refChips {
						part := pt
						lbl := part.Path
						if lbl == "" {
							lbl = part.Filename
						}
						if lbl == "" {
							lbl = part.Text
						}
						icon := "doc.text"
						if part.Type == "drive_ref" {
							icon = "externaldrive"
						} else if part.Type == "diff_ref" {
							icon = "doc.on.doc"
						}
						chip := theme.ButtonFrame(fmt.Sprintf("amsg-chip-%s-%d", msgID, i), theme.ButtonSecondary, theme.SizeCompact, false).
							Label(lbl)
						chip.OnClick(func() {
							var tab state.PaneTab
							switch part.Type {
							case "diff_ref":
								st.OpenPaneTab(threadID, "", state.PaneTab{Kind: state.PaneDiffs, Title: "Diffs", Path: part.Path, Closable: true})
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
							theme.Icon(icon, 12, p.TextMuted)
							theme.Label(theme.Mono, lbl, p.TextSecondary).Style(mygostyle.SingleLine(true))
						})
					}
				})
			})

			// Buttons the agent attached to this reply.
			renderReplyActions(st, "amsg-actions-"+msgID, threadID, func() []protocol.ReplyAction {
				return st.ReplyActionsForMessage(threadID, msgID)
			})

			// Footer: live state, the model and time, then the actions,
			// which show while the message is hovered or holds the focus.
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space2)).Children(func() {
				ui.Dynamic(func() {
					m := msgFn()
					if m == nil {
						return
					}
					p := pFn()
					ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8), mygostyle.Padding(0, theme.Space6, 0, 0)).Children(func() {
						if m.Status == "streaming" {
							theme.Activity(14, true)
						}
						if m.Status == "aborted" {
							theme.TonalChip(theme.ToneWarning, "Stopped")
						}
						if m.ModelID != "" {
							theme.Label(theme.SmallStrong, modelDisplayName(st, "", m.ModelID), p.TextMuted).Style(mygostyle.SingleLine(true))
						}
					})
				})
				renderRelativeTime("amsg-time-"+msgID, func() time.Time { return agentMessageTime(msgFn()) }, pFn)

				ui.Show(func() bool {
					m := msgFn()
					return m != nil && strings.TrimSpace(m.Text) != ""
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
						hoverReveal(ghostAction("amsg-copy-"+msgID, "Copy message", "Copy", "doc.on.doc", nil, copyFn), revealFn)
					})
					hoverReveal(ghostAction("amsg-quote-"+msgID, "Add message to chat", "Add to chat", "text.quote", nil, func() {
						m := ui.Untrack(msgFn)
						if m == nil {
							return
						}
						st.AddToChat(threadID, m.Text)
					}), revealFn)
				})
			})
		})
}

// agentMessageTime is when m settled, or zero while it still streams.
func agentMessageTime(m *protocol.Message) time.Time {
	if m == nil || m.Status == "streaming" {
		return time.Time{}
	}
	if m.UpdatedAt.IsZero() {
		return m.CreatedAt
	}
	return m.UpdatedAt
}

// untilRelativeChange is how long state.FormatRelativeAgo(now, ts) keeps its
// current text.
func untilRelativeChange(now, ts time.Time) time.Duration {
	d := now.Sub(ts)
	unit := 24 * time.Hour
	switch {
	case d < time.Minute:
		return time.Minute - d
	case d < time.Hour:
		unit = time.Minute
	case d < 24*time.Hour:
		unit = time.Hour
	}
	return unit - d%unit
}

// renderRelativeTime shows how long ago atFn was, with the exact local time in
// its tooltip, and nothing while atFn is zero. The label updates in place, so
// a tick does not dismiss an open tooltip.
func renderRelativeTime(key string, atFn func() time.Time, pFn func() theme.Palette) {
	c := ui.Current()
	ui.Show(func() bool { return !atFn().IsZero() }, func() {
		tick := ui.NewSignal(0)
		type wake struct {
			at     int64
			tick   int
			active bool
		}
		// Timers can stall while the machine sleeps, so the window becoming
		// active refreshes the label too.
		wakeFn := func() wake {
			return wake{at: atFn().UnixNano(), tick: tick.Get(), active: c.WindowActive().Get()}
		}
		ui.Watch(wakeFn, func(cur, _ wake) {
			ui.OnCleanup(c.After(untilRelativeChange(c.Now(), time.Unix(0, cur.at)), func() {
				tick.Update(func(v int) int { return v + 1 })
			}))
		})
		theme.Tabular(theme.Readout.Apply(ui.Text(func() string {
			_ = wakeFn()
			return state.FormatRelativeAgo(c.Now(), atFn())
		}))).Key(key).
			Tooltip(func() string { return atFn().Local().Format("Mon, Jan 2, 2006 at 15:04:05") }).
			Style(
				mygostyle.TextColor(func() mygostyle.Color { return pFn().TextMuted }),
				mygostyle.Padding(0, theme.Space6, 0, 0),
				mygostyle.SingleLine(true),
			)
	})
}

// renderThinking is the reasoning disclosure: one quiet row that opens to the
// text beside a hairline.
func renderThinking(key string, textFn func() string, open *ui.Signal[bool], pFn func() theme.Palette) {
	isOpen := func() bool { return open != nil && open.Get() }
	ui.Column().Key(key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space6)).Children(func() {
		hovered := ui.NewSignal(false)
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
			OnHover(hovered.Set)
		hdr.OnClick(func() {
			if open != nil {
				open.Set(!open.Peek())
			}
		})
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
		ui.Show(isOpen, func() {
			ui.Column().
				Style(
					mygostyle.Width(mygostyle.Fill),
					mygostyle.Padding(theme.Space2, 0, theme.Space2, theme.Space12),
					mygostyle.BorderColor(func() mygostyle.Color { return pFn().Accent.Alpha(0.42) }),
					mygostyle.BorderWidth(mygostyle.Pad(0, 0, 0, theme.HairlineWidth).Logical()),
				).
				Children(func() {
					theme.Body.Apply(ui.Text(textFn)).Style(
						mygostyle.TextColor(func() mygostyle.Color { return pFn().TextSecondary }),
						mygostyle.LineHeight(1.5),
					)
				})
		})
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
	runningCount, failedCount := 0, 0
	var totalMs int64
	for _, it := range items {
		totalMs += it.DurationMs
		switch it.Phase {
		case protocol.TurnPhaseForming, protocol.TurnPhaseRunning:
			runningCount++
		case protocol.TurnPhaseFailed:
			failedCount++
		}
	}

	// Default collapsed; expand only when explicitly toggled by the user.
	var openSig *ui.Signal[bool]
	if ts != nil {
		openSig = ts.clusterOpen(clusterKey)
	}
	isOpen := func() bool { return openSig != nil && openSig.Get() }

	summary := fmt.Sprintf("%d tool action", len(items))
	if len(items) != 1 {
		summary += "s"
	}
	if runningCount > 0 {
		summary += fmt.Sprintf(" · %d running", runningCount)
	} else if failedCount > 0 {
		summary += fmt.Sprintf(" · %d failed", failedCount)
	}
	if totalMs > 0 {
		summary += fmt.Sprintf(" · %s", formatDurationMs(totalMs))
	}

	ui.Column().Key(clusterKey).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space8)).
		Children(func() {
			// A quiet centered summary that discloses the actions.
			ui.Row().Key(clusterKey+"-line").
				Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8)).
				Children(func() {
					rule := func() {
						ui.Box().Style(mygostyle.Height(theme.HairlineWidth), mygostyle.Grow(1), mygostyle.Background(func() mygostyle.Color { return pFn().BorderSubtle }))
					}
					rule()
					hovered := ui.NewSignal(false)
					fgFn := func() mygostyle.Color {
						p := pFn()
						if runningCount > 0 {
							return p.AccentInk
						}
						if failedCount > 0 {
							return p.DangerInk
						}
						if hovered.Get() {
							return p.TextSecondary
						}
						return p.TextMuted
					}
					hdr := ui.ButtonBase().Key(clusterKey+"-hdr").
						Style(
							mygostyle.Height(theme.SizeCompact.Height()),
							mygostyle.Padding(0, theme.Space8),
							mygostyle.Radius(theme.ControlRadius),
							mygostyle.Align(mygostyle.Center),
							mygostyle.Gap(theme.Space6),
							mygostyle.Cursor(mygostyle.CursorPointer),
							mygostyle.Background(func() mygostyle.Color {
								p := pFn()
								if runningCount > 0 {
									if hovered.Get() {
										return p.Active
									}
									return p.AccentSoft
								}
								if hovered.Get() {
									return p.Hover
								}
								return mygostyle.Transparent
							}),
							theme.HoverFade,
						).
						Label(summary).
						Expanded(isOpen).
						OnHover(hovered.Set)
					hdr.OnClick(func() {
						if openSig != nil {
							openSig.Set(!openSig.Peek())
						}
					})
					hdr.Children(func() {
						ui.Dynamic(func() {
							p := pFn()
							switch {
							case runningCount > 0:
								theme.Icon("terminal", 12, p.AccentInk)
							case failedCount > 0:
								theme.Icon("exclamationmark.triangle", 12, p.DangerInk)
							default:
								theme.Icon("checkmark", 12, p.SuccessInk)
							}
						})
						theme.Tabular(theme.Readout.Apply(ui.Text(summary))).Style(mygostyle.TextColor(fgFn), mygostyle.SingleLine(true))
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

			ui.Show(isOpen, func() {
				ui.Column().Key(clusterKey + "-items").
					Style(mygostyle.Width(mygostyle.Fill)).
					Children(func() {
						// The rail runs from the first node to the last; each node
						// covers it with the panel color.
						if len(items) > 1 {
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
						for i, item := range items {
							renderToolRow(st, ts, threadID, item, i == len(items)-1)
						}
					})
			})
		})
}

// toolRailWidth is the gutter of an expanded tool cluster: a node per action
// on a vertical hairline.
const toolRailWidth float32 = 20

func renderToolRow(st *state.AppState, ts *chatViewState, threadID string, item protocol.TurnItem, last bool) {
	c := ui.Current()
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}
	p := ui.Untrack(pFn)

	title := item.Title
	if state.IsVisualPreviewTool(item.ToolName) {
		if item.Phase == protocol.TurnPhaseForming || item.Phase == protocol.TurnPhaseRunning {
			title = "Previewing visual"
		} else {
			title = "Previewed visual"
		}
	}
	if title == "" {
		title = item.ToolName
	}
	if title == "" {
		title = string(item.Kind)
	}

	liveOutFn := func() string {
		if st != nil {
			st.Track(state.DomainData)
			st.TrackThreadMessages(threadID)
			if s := st.CommandOutputs[item.ID]; s != "" {
				return s
			}
		}
		return item.OutputPreview
	}
	hasOutputFn := func() bool {
		return liveOutFn() != "" || item.Error != "" || item.JournalLength > 0
	}
	var showOutSig *ui.Signal[bool]
	if ts != nil {
		showOutSig = ts.toolOutOpen(item.ID)
	}
	isOutOpen := func() bool { return showOutSig != nil && showOutSig.Get() }
	lineH := theme.SizeDefault.Height()
	// A touched path that is also the argument opens from the argument
	// itself rather than from a second chip below it.
	argPath := slices.Index(item.TouchedPaths, item.InputSummary)
	openPath := func(path string) {
		tab := state.PaneTab{
			Kind:     state.PaneFile,
			Title:    filepath.Base(path),
			Path:     path,
			Closable: true,
		}
		if !panes.OpenImageFile(st, threadID, tab) {
			st.OpenPaneTab(threadID, "", tab)
		}
	}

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
							theme.Spinner(12, p.AccentInk)
						} else {
							icon, col := toolKindMeta(item.Kind, item.Phase, p)
							theme.Icon(icon, theme.IconControl, col)
						}
					})
			})

			body := ui.Column().Style(mygostyle.Grow(1), mygostyle.MinWidth(0), mygostyle.Gap(theme.Space4))
			if !last {
				body.Style(mygostyle.Padding(0, 0, theme.Space2, 0))
			}
			body.Children(func() {
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(lineH), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8)).Children(func() {
					ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8), mygostyle.Grow(1), mygostyle.MinWidth(0)).Children(func() {
						theme.Label(theme.BodyStrong, title, p.Text).Style(mygostyle.SingleLine(true), mygostyle.NoShrink(true))
						switch {
						case argPath >= 0:
							path := item.InputSummary
							hovered := ui.NewSignal(false)
							arg := ui.ButtonBase().Key(fmt.Sprintf("trow-fp-%s-%d", item.ID, argPath)).
								Style(
									mygostyle.Shrink(1),
									mygostyle.MinWidth(0),
									mygostyle.Padding(theme.Space2, theme.Space4),
									mygostyle.Radius(theme.KbdRadius),
									mygostyle.Cursor(mygostyle.CursorPointer),
									mygostyle.Background(func() mygostyle.Color {
										if hovered.Get() {
											return pFn().Hover
										}
										return mygostyle.Transparent
									}),
									theme.HoverFade,
								).
								Label("Open " + path).
								OnHover(hovered.Set)
							arg.OnClick(func() { openPath(path) })
							arg.Children(func() {
								theme.Mono.Apply(ui.Text(path)).Style(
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
						case item.InputSummary != "" && item.InputSummary != title:
							theme.Label(theme.Mono, item.InputSummary, p.TextMuted).Style(mygostyle.SingleLine(true), mygostyle.Shrink(1), mygostyle.MinWidth(0))
						}
					})
					ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space6), mygostyle.NoShrink(true)).Children(func() {
						if item.ExitCode != nil && *item.ExitCode != 0 {
							theme.TonalChip(theme.ToneDanger, "exit "+strconv.Itoa(*item.ExitCode))
						} else if item.ExitCode == nil && item.Phase == protocol.TurnPhaseFailed {
							theme.TonalChip(theme.ToneDanger, string(item.Phase))
						}
						if item.DurationMs > 0 {
							theme.Tabular(theme.Label(theme.Small, formatDurationMs(item.DurationMs), p.TextMuted)).
								Style(mygostyle.TextAlign(mygostyle.End), mygostyle.MinWidth(44), mygostyle.SingleLine(true))
						}
						ui.Show(hasOutputFn, func() {
							ui.Show(isOutOpen, func() {
								ghostAction("trow-out-btn-"+item.ID, "Hide "+title, "Hide", "chevron.down", nil, func() {
									if showOutSig != nil {
										showOutSig.Set(false)
									}
								})
							}, func() {
								ghostAction("trow-out-btn-"+item.ID, "Output "+title, "Output", "chevron.right", nil, func() {
									if showOutSig != nil {
										showOutSig.Set(true)
									}
								})
							})
						})
					})
				})

				// Touched files, each opening in a file pane, or an image in the lightbox.
				if len(item.TouchedPaths) > 0 && (argPath < 0 || len(item.TouchedPaths) > 1) {
					ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Gap(theme.Space4)).Children(func() {
						for i, tp := range item.TouchedPaths {
							if i == argPath {
								continue
							}
							path := tp
							chip := theme.ButtonFrame(fmt.Sprintf("trow-fp-%s-%d", item.ID, i), theme.ButtonGhost, theme.SizeCompact, false).
								Style(mygostyle.Background(func() mygostyle.Color { return pFn().Hover })).
								Label("Open " + path)
							chip.OnClick(func() { openPath(path) })
							chip.Children(func() {
								theme.Icon("doc.text", 12, p.TextMuted)
								theme.Label(theme.Mono, path, p.TextSecondary).Style(mygostyle.SingleLine(true))
							})
						}
					})
				}

				// Expandable live command output tail on the code surface.
				ui.Show(isOutOpen, func() {
					ui.Column().Key("trow-out-box-"+item.ID).
						Style(
							mygostyle.Width(mygostyle.Fill),
							mygostyle.Padding(theme.Space8, theme.Space12),
							mygostyle.Gap(theme.Space6),
							mygostyle.Radius(theme.CardRadius),
							mygostyle.Background(func() mygostyle.Color { return pFn().CodeBg }),
						).
						Children(func() {
							ui.Dynamic(func() {
								p := pFn()
								liveOut := liveOutFn()
								displayOut := liveOut
								if displayOut == "" && item.Error != "" {
									displayOut = item.Error
								}
								if displayOut == "" {
									displayOut = "(no preview captured yet)"
								}
								outCol := p.TextSecondary
								if liveOut == "" && item.Error != "" {
									outCol = p.DangerInk
								}
								theme.Label(theme.Mono, displayOut, outCol)

								if item.Error != "" && liveOut != "" {
									theme.Label(theme.Mono, "Error: "+item.Error, p.DangerInk)
								}

								loaded := ts != nil && ts.loadedFullOut(item.ID).Get()
								loading := ts != nil && ts.loadingFullOut(item.ID).Get()
								if !loaded {
									loadLbl := "Load full output"
									if loading {
										loadLbl = "Loading..."
									}
									ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Justify(mygostyle.End)).Children(func() {
										b := theme.Button("trow-loadfull-"+item.ID, theme.ButtonSpec{
											Variant:  theme.ButtonGhost,
											Size:     theme.SizeCompact,
											Label:    loadLbl,
											Loading:  loading,
											Disabled: loading,
										})
										if !loading {
											b.OnClick(func() {
												loadFullToolOutput(st, ts, threadID, item.ID)
											})
										}
									})
								}
							})
						})
				})
			})
		})
}

func loadFullToolOutput(st *state.AppState, ts *chatViewState, threadID, itemID string) {
	if ts != nil {
		ts.loadingFullOut(itemID).Set(true)
	}
	var out string
	runBackendWithTimeout(st, 2*time.Minute, func(ctx context.Context) error {
		var err error
		out, err = readFullToolOutput(ctx, st.Backend, threadID, itemID)
		return err
	}, func(err error) {
		if ts != nil {
			ts.loadingFullOut(itemID).Set(false)
		}
		if err != nil {
			st.PushToast(state.ToastError, "The output couldn't be loaded", err.Error())
			return
		}
		if out != "" {
			if st.CommandOutputs == nil {
				st.CommandOutputs = make(map[string]string)
			}
			st.CommandOutputs[itemID] = out
			st.Touch(state.DomainData)
		}
		if ts != nil {
			ts.loadedFullOut(itemID).Set(true)
		}
	})
}

// A very long output shows its start and its end, where the result is.
const (
	fullOutputStart = 32 << 10
	fullOutputEnd   = 96 << 10
)

// readFullToolOutput reads all that a command has printed, which the hub gives
// a part at a time.
func readFullToolOutput(ctx context.Context, backend state.Backend, threadID, itemID string) (string, error) {
	var start, end strings.Builder
	left := 0 // bytes between the two
	for offset := int64(0); ; {
		var res protocol.ThreadReadToolOutputResult
		if err := backend.Call(ctx, protocol.MethodThreadReadToolOutput, protocol.ThreadReadToolOutputParams{
			ThreadID: threadID, ItemID: itemID, Offset: offset,
		}, &res); err != nil {
			return "", err
		}
		part := res.Content
		if room := fullOutputStart - start.Len(); left == 0 && end.Len() == 0 && room > 0 {
			n := min(room, len(part))
			start.WriteString(part[:n])
			part = part[n:]
		}
		end.WriteString(part)
		if over := end.Len() - fullOutputEnd; over > fullOutputEnd || res.EOF && over > 0 {
			tail := end.String()[over:]
			end.Reset()
			end.WriteString(tail)
			left += over
		}
		if res.EOF || res.NextOffset <= offset {
			break
		}
		offset = res.NextOffset
	}
	if left == 0 {
		return start.String() + end.String(), nil
	}
	return strings.ToValidUTF8(fmt.Sprintf("%s\n\n… %d KB left out …\n\n%s", start.String(), (left+1023)/1024, end.String()), ""), nil
}

func toolKindMeta(kind protocol.TurnItemKind, phase protocol.TurnItemPhase, p theme.Palette) (string, mygostyle.Color) {
	col := p.TextMuted
	if phase == protocol.TurnPhaseFailed {
		col = p.Danger
	}
	switch kind {
	case protocol.TurnItemCommand:
		return "terminal", col
	case protocol.TurnItemFileEdit:
		return "square.and.pencil", col
	case protocol.TurnItemFileRead:
		return "doc.text", col
	case protocol.TurnItemSearch, protocol.TurnItemWebSearch:
		return "magnifyingglass", col
	case protocol.TurnItemSubagent:
		return "sparkles", col
	default:
		return "bolt", col
	}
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
	p := ui.Untrack(pFn)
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
					theme.Label(theme.BodyStrong, data.Title, p.Text).Style(mygostyle.SingleLine(true), mygostyle.Grow(1))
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
							markdown.View(data.FullBody, mdOpts).Key(key + "-md").Style(mygostyle.Width(mygostyle.Fill))
						})

						if data.Branch != "" || data.FromThreadID != "" {
							ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.SpaceBetween), mygostyle.Wrap(true), mygostyle.Gap(theme.Space8)).Children(func() {
								if data.Branch != "" {
									theme.Label(theme.Mono, "Branch: "+data.Branch, p.TextMuted).Style(mygostyle.SingleLine(true))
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
					theme.Label(theme.Small, previews.Text(expandKey, data.Preview), p.TextSecondary).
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
	p := ui.Untrack(pFn)
	primary := ""
	if len(paths) > 0 {
		primary = paths[0]
	}
	title := primary

	hovered := ui.NewSignal(false)
	card := theme.CardButton(key).
		Style(
			mygostyle.Width(mygostyle.Fill),
			mygostyle.Padding(theme.Space6, theme.Space6, theme.Space6, theme.Space12),
			mygostyle.Gap(theme.Space4),
		).
		Label("Open diff for " + title).
		OnHover(hovered.Set)
	viewFgFn := func() mygostyle.Color {
		p := pFn()
		if hovered.Get() {
			return p.Text
		}
		return p.TextSecondary
	}
	card.OnClick(func() {
		st.OpenPaneTab(threadID, "", state.PaneTab{
			Kind:     state.PaneDiffs,
			Title:    "Diffs",
			Path:     primary,
			Closable: true,
		})
	})
	card.Children(func() {
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space2)).Children(func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8)).Children(func() {
				theme.Icon("doc.on.doc", theme.IconControl, p.TextMuted).Style(mygostyle.NoShrink(true))
				theme.Label(theme.Mono, title, p.Text).Style(mygostyle.SingleLine(true), mygostyle.Grow(1), mygostyle.MinWidth(0))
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
					for _, path := range paths[1:] {
						theme.Label(theme.Mono, path, p.TextMuted).Style(mygostyle.SingleLine(true))
					}
				})
			}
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

func renderWaitingMarker(st *state.AppState, key, title, detail string, onCancel func()) {
	c := ui.Current()
	if strings.TrimSpace(title) == "" {
		title = "Thinking…"
	}
	ui.Row().Key(key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space4, 0), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.SpaceBetween), mygostyle.Gap(theme.Space8)).
		Children(func() {
			ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8), mygostyle.Grow(1), mygostyle.MinWidth(0)).Children(func() {
				ui.Show(func() bool { return !c.Preferences().ReduceMotion }, func() {
					pulse := ui.Keyframes([]ui.Keyframe{
						{Value: 0.45, Ease: ui.EaseInOut},
						{At: 700 * time.Millisecond, Value: 1, Ease: ui.EaseInOut},
						{At: 1400 * time.Millisecond, Value: 0.45},
					}, ui.KeyframeOptions{Repeat: ui.RepeatForever})
					theme.Dot(mygostyle.Palette.Accent).Key(key + "-dot").Style(ui.LiveOpacity(pulse))
				}, func() {
					theme.Dot(mygostyle.Palette.Accent).Key(key + "-dot")
				})
				theme.ShimmerText(title, theme.Small.Spec().Size, mygostyle.Color{}, mygostyle.Color{})
				if detail != "" {
					theme.Small.Apply(ui.Text(detail)).Style(mygostyle.TextColor(func() mygostyle.Color { return threadPaletteCtx(c, st).TextFaint }), mygostyle.SingleLine(true), mygostyle.NoShrink(true))
				}
			})
			if onCancel != nil {
				ghostAction(key+"-cancel", "Cancel active run", "Cancel", "", nil, onCancel)
			}
		})
}

func renderSummaryCard(st *state.AppState, ts *chatViewState, key, title, detail string) {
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

	// A quiet centered divider that discloses the summary.
	ui.Column().Key(key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space8)).
		Children(func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space12)).Children(func() {
				ui.Box().Style(mygostyle.Grow(1), mygostyle.Height(theme.HairlineWidth), mygostyle.Background(func() mygostyle.Color { return pFn().Hairline }))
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
						theme.Body.Apply(ui.Text(detail)).Style(mygostyle.TextColor(func() mygostyle.Color { return pFn().TextSecondary }))
					})
			})
		})
}

func renderErrorRow(st *state.AppState, threadID, key string, msgIdx int, detail string) {
	c := ui.Current()
	pFn := func() theme.Palette {
		if st != nil {
			st.Track(state.DomainTheme)
		}
		return threadPaletteCtx(c, st)
	}
	p := ui.Untrack(pFn)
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
				theme.Icon("exclamationmark.triangle", theme.IconControl, p.DangerInk).Style(mygostyle.NoShrink(true))
				theme.Label(theme.Body, detail, p.DangerInk).Style(mygostyle.Grow(1), mygostyle.Basis(0))
			})
			ui.Show(func() bool { return msgIDFn() != "" }, func() {
				theme.Button(key+"-retry", theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: "Retry"}).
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
		attIDs = append(attIDs, a.ID)
		cacheSentThumb(a.ID, a.SHA256, a.Thumb)
		cacheSentCard(a.ID, a.SHA256, a.Card)
		atts = append(atts, protocol.Attachment{
			ID:        a.ID,
			ThreadID:  threadID,
			Filename:  a.Filename,
			LocalPath: a.Path,
			MimeType:  a.MimeType,
			Size:      a.Size,
			SHA256:    a.SHA256,
			CreatedAt: now,
		})
	}

	return attIDs, atts
}

// attachmentSendTime is what copying atts to a thread's host may add to a
// send: a second for each 64 kB, as the client allows an upload.
func attachmentSendTime(atts []protocol.Attachment) time.Duration {
	var size int64
	for _, a := range atts {
		size += a.Size
	}
	return time.Duration(size/(64<<10)) * time.Second
}

// sendThreadMessage sends text with attachments, using cs for the model,
// permission and delivery settings. busyDelivery, "steer" or "queue", says how
// it reaches a running turn; "" goes by the setting. If the hub doesn't take
// it, the composer gets it back.
func sendThreadMessage(st *state.AppState, cs *composerState, threadID, text string, attachments []composerAttachment, isRunning bool, busyDelivery string) {
	postThreadMessage(st, cs, threadID, text, attachments, isRunning, true, busyDelivery)
}

func postThreadMessage(st *state.AppState, cs *composerState, threadID, text string, attachments []composerAttachment, isRunning, giveBack bool, busyDelivery string) {
	if st == nil || threadID == "" {
		return
	}
	now := time.Now()
	attIDs, atts := messageAttachments(threadID, attachments)
	prevStatus := protocol.ThreadStatusIdle
	if th, ok := st.FindThread(threadID); ok && th != nil {
		prevStatus = th.Status
	}

	delivery := "auto"
	steer := isRunning && cmp.Or(busyDelivery, busyDeliveryFor(st, cs, threadID)) == "steer"
	var optimisticID, queuedID string
	if isRunning && !steer {
		delivery = "queue"
		qm := protocol.QueuedMessage{
			ID:          fmt.Sprintf("qm-%d", now.UnixNano()),
			ThreadID:    threadID,
			Text:        text,
			Attachments: atts,
			Mode:        "queue",
			Position:    len(st.QueuedMessages[threadID]),
			CreatedAt:   now,
		}
		queuedID = qm.ID
		if st.QueuedMessages == nil {
			st.QueuedMessages = make(map[string][]protocol.QueuedMessage)
		}
		st.QueuedMessages[threadID] = append(st.QueuedMessages[threadID], qm)
		st.TrackSendingMessage(qm.ID)
		st.Touch(state.DomainData)
	} else {
		msg := protocol.Message{
			ID:            fmt.Sprintf("msg-user-%d", now.UnixNano()),
			ThreadID:      threadID,
			Role:          protocol.RoleUser,
			Status:        "complete",
			Text:          text,
			Attachments:   atts,
			ActiveVersion: 1,
			VersionCount:  1,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if st.ActiveMessages == nil {
			st.ActiveMessages = make(map[string][]protocol.Message)
		}
		st.ActiveMessages[threadID] = append(st.ActiveMessages[threadID], msg)
		st.Touch(state.DomainMessages)
		optimisticID = msg.ID
		st.TrackSendingMessage(msg.ID)
		if !steer {
			delete(st.ThreadErrors, threadID)
			st.Touch(state.DomainData)
			st.SetThreadStatus(threadID, protocol.ThreadStatusWorking)
		}
	}

	var perm protocol.PermissionMode
	var providerID, modelID string
	var effort protocol.ReasoningEffort
	var speed protocol.ModelSpeed
	if cs != nil {
		perm = cs.PermissionMode.Peek()
		providerID = cs.ProviderID.Peek()
		modelID = cs.ModelID.Peek()
		effort = cs.Effort.Peek()
		speed = cs.Speed.Peek()
	}
	if th, ok := st.FindThread(threadID); ok && th != nil && th.Kind == protocol.ThreadKindCaptain {
		// The composer doesn't show a Captain's access, so a message must not
		// change it: the hub goes by what the Captain has.
		perm = ""
	}

	params := protocol.MessageSendParams{
		ThreadID:       threadID,
		Text:           text,
		AttachmentIDs:  attIDs,
		Delivery:       delivery,
		ProviderID:     providerID,
		ModelID:        modelID,
		Effort:         effort,
		Speed:          speed,
		PermissionMode: perm,
	}
	epoch := st.HubEpoch()
	// The hub answers once the thread's host has the attachments.
	timeout := st.MessageTimeout(threadID, 20*time.Second) + attachmentSendTime(atts)
	var res protocol.MessageSendResult
	runBackendWithTimeout(st, timeout, func(ctx context.Context) (err error) {
		res, err = st.Backend.SendMessage(ctx, params)
		return err
	}, func(err error) {
		st.SendingMessageAnswered(threadID, cmp.Or(optimisticID, queuedID), res)
		if st.HubEpoch() != epoch || err == nil {
			return
		}
		if !steer {
			if cur, ok := st.FindThread(threadID); ok && cur.Status == protocol.ThreadStatusWorking && cur.ActiveRunID == "" {
				st.SetThreadStatus(threadID, prevStatus)
			}
			if st.ThreadErrors == nil {
				st.ThreadErrors = make(map[string]string)
			}
			st.ThreadErrors[threadID] = err.Error()
			st.Touch(state.DomainData)
		}
		if optimisticID != "" {
			st.ActiveMessages[threadID] = slices.DeleteFunc(st.ActiveMessages[threadID], func(m protocol.Message) bool { return m.ID == optimisticID })
			st.Touch(state.DomainMessages)
		}
		if queuedID != "" {
			st.QueuedMessages[threadID] = slices.DeleteFunc(st.QueuedMessages[threadID], func(m protocol.QueuedMessage) bool { return m.ID == queuedID })
			st.Touch(state.DomainData)
		}
		if giveBack {
			// The composer brings it back once it is empty.
			st.SaveUnsentMessage(threadID, text, atts)
		}
		detail := err.Error()
		var refused *protocol.RPCError
		if giveBack && !errors.As(err, &refused) && !errors.Is(err, state.ErrBackendUnavailable) {
			// The answer didn't come, which doesn't say that the message didn't arrive.
			detail += ". It may have arrived all the same, so look before you send it again."
		}
		st.PushToast(state.ToastError, "Failed to send message", detail)
	})
}

// pendingSteerNote is shown under a steered message the agent has not taken
// yet: providers such as Claude hold a steer until the current tool call ends.
const pendingSteerNote = "Waiting for the agent's current step to finish"

// renderPendingSteer marks a steered message the provider has not taken yet
// and offers to interrupt the running turn to deliver it now.
func renderPendingSteer(st *state.AppState, threadID, msgID string) {
	ui.Row().Key("umsg-steer-pending-"+msgID).
		Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space6)).
		Children(func() {
			theme.Icon("clock", 12, mygostyle.Palette.TextMuted)
			theme.Label(theme.Small, pendingSteerNote, mygostyle.Palette.TextMuted).Style(mygostyle.SingleLine(true))
			theme.Button("umsg-steer-interrupt-"+msgID, theme.ButtonSpec{
				Variant: theme.ButtonDangerCharged,
				Size:    theme.SizeCompact,
				Icon:    "bolt",
				Label:   "Interrupt now",
			}).OnClick(func() {
				interruptPendingSteer(st, threadID, msgID)
			})
		})
}

// interruptPendingSteer interrupts the running turn and delivers the pending
// steered message msgID as the next turn.
func interruptPendingSteer(st *state.AppState, threadID, msgID string) {
	if st == nil || threadID == "" || msgID == "" {
		return
	}
	setSteerPending(st, threadID, msgID, false)
	var res protocol.MessageInterruptSteerResult
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodMessageInterruptSteer, protocol.MessageInterruptSteerParams{
			ThreadID:  threadID,
			MessageID: msgID,
		}, &res)
	}, func(err error) {
		if res.StillPending || err != nil {
			// The hub could not take the steer back or the RPC failed; keep it pending.
			setSteerPending(st, threadID, msgID, true)
		}
		if err != nil {
			st.PushToast(state.ToastError, "Interrupt failed", err.Error())
		}
	})
}

func setSteerPending(st *state.AppState, threadID, msgID string, pending bool) {
	msgs := st.ActiveMessages[threadID]
	if i := slices.IndexFunc(msgs, func(m protocol.Message) bool { return m.ID == msgID }); i >= 0 {
		msgs[i].SteerPending = pending
		st.Touch(state.DomainMessages)
	}
}

func formatDurationMs(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
}
