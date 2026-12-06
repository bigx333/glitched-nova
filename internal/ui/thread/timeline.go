package thread

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/plugins/glass"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown/parser"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/tile"
)

type timelineEntryKind uint8

const (
	entryUserMessage timelineEntryKind = iota
	entryCaptainBootstrap
	entryAgentMessage
	entryActivityCluster
	entryNotificationCard
	entryHTMLVisualCard
	entryDiffCard
	entryWaitingMarker
	entrySummaryCard
	entryErrorRow
	entrySetupProgress
)

type timelineEntry struct {
	Key        string
	Kind       timelineEntryKind
	MessageIdx int                 // index into st.ActiveMessages[threadID], or -1
	Items      []protocol.TurnItem // for entryActivityCluster / entryDiffCard / entryWaitingMarker
	DiffPaths  []string
	Title      string
	Detail     string
}

// chatViewState stores persistent per-thread timeline state in ui.Local.
// Strictly plain Go values, ui.ListState, and *markdown.Options (zero transient ui.* types).
type chatViewState struct {
	ListState         ui.ListState
	ExpandedCluster   map[string]bool
	ExpandedToolOut   map[string]bool
	ExpandedReason    map[string]*bool
	ExpandedSummary   map[string]bool
	ExpandedBootstrap map[string]bool
	LoadedFullOut     map[string]bool
	LoadingFullOut    map[string]bool
	EditingMsgID      string
	EditDraft         string
	CopiedMsgID       string
	MarkdownOpts      *markdown.Options
	UserMarkdownOpts  *markdown.Options
	UserMarkdown      state.UserMarkdownCache
	MarkdownDark      bool
	NotifPreviews     state.PlainPreviewCache
	HistoryLoaded     bool
	HistoryLoading    bool
	HistoryHasMore    bool
	OlderLoading      bool
	TocOpen           bool
	TocTab            string
	TocScrolledTo     string
	LastConn          state.ConnectionStatus
}

type chatViewStateKey struct{}

// liveRevealKey keys whether an assistant message row has been mounted while
// its message was streaming (see renderAgentMessage).
type liveRevealKey struct{}

func newChatViewState() chatViewState {
	return chatViewState{
		ListState: ui.ListState{
			FollowEnd: true,
		},
		ExpandedCluster:   make(map[string]bool),
		ExpandedToolOut:   make(map[string]bool),
		ExpandedReason:    make(map[string]*bool),
		ExpandedSummary:   make(map[string]bool),
		ExpandedBootstrap: make(map[string]bool),
		LoadedFullOut:     make(map[string]bool),
		LoadingFullOut:    make(map[string]bool),
	}
}

func (ts *chatViewState) reasonOpenPtr(key string) *bool {
	if ts == nil {
		open := false
		return &open
	}
	if ts.ExpandedReason == nil {
		ts.ExpandedReason = make(map[string]*bool)
	}
	if ptr, ok := ts.ExpandedReason[key]; ok && ptr != nil {
		return ptr
	}
	open := false
	ts.ExpandedReason[key] = &open
	return ts.ExpandedReason[key]
}

// ThreadWorkspaceView renders Nova's full tiling workspace for threadID, wiring
// ChatView into PaneChat tabs and delegating all other pane kinds to renderPane.
func ThreadWorkspaceView(c *ui.Context, st *state.AppState, threadID string, renderPane tile.PaneRenderer) ui.Element {
	return tile.Surface(c, st, threadID, func(pc *ui.Context, tab state.PaneTab, leafID string, active bool) ui.Element {
		if tab.Kind == state.PaneChat {
			return ChatView(pc, st, threadID)
		}
		if renderPane != nil {
			return renderPane(pc, tab, leafID, active)
		}
		label, icon := state.PaneKindMeta(tab.Kind)
		title := tab.Title
		if title == "" {
			title = label
		}
		return theme.EmptyState(pc, icon, title, "Open pane "+title, nil)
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
func ChatView(c *ui.Context, st *state.AppState, threadID string) ui.Element {
	if st == nil {
		st = state.NewAppState(nil)
	}
	p := threadPalette(c, st)
	services := c.Services()

	canvasBg := p.Canvas
	if st.HasCanvasBackground() {
		canvasBg = ui.Color{}
	}

	root := ui.Column(c.Key("chat-view-"+threadID)).
		Grow(1).
		Fill().
		Background(canvasBg).
		Clip()

	ts := ui.Local(root, chatViewStateKey{}, newChatViewState)
	cs := ui.Local(root, composerStateKey{}, func() composerState {
		return composerState{}
	})
	resolveComposerDefaults(cs, st, threadID)
	if applyChatQuotes(st, cs, threadID) {
		cs.InputHandle.Focus(c)
	}

	// Maintain theme-synced markdown.Options for streaming & settled messages.
	if ts.MarkdownOpts == nil || ts.MarkdownDark != p.Dark {
		ts.MarkdownDark = p.Dark
		ts.MarkdownOpts = buildMarkdownOptions(c, st, threadID, p, services)
		// User bubbles are filled with tk.Secondary, the color inline code uses,
		// so their inline code takes the card color to stay visible.
		ts.UserMarkdownOpts = buildMarkdownOptions(c, st, threadID, p, services)
		ts.UserMarkdownOpts.Theme.CodeBackground = novaStyle(p).Card
	}

	// Lazily load persisted thread history (messages, turn items, pending requests,
	// queued messages) from the daemon when opening a thread or reconnecting.
	// Never query the daemon for client-side pending launch placeholder IDs.
	isPending := state.IsPendingLaunchID(threadID)
	pl := st.PendingLaunch(threadID)
	if st.Connection == state.ConnConnected && ts.LastConn != state.ConnConnected {
		ts.HistoryLoaded = false
	}
	ts.LastConn = st.Connection
	if threadID != "" && !isPending && st.Backend != nil && st.Connection == state.ConnConnected && !ts.HistoryLoaded && !ts.HistoryLoading {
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
			ts.HistoryLoading = false
			if err == nil {
				ts.HistoryLoaded = true
				ts.HistoryHasMore = loaded.HasMore
				st.ApplyMessageList(tid, loaded)
			} else if errors.Is(err, state.ErrBackendUnavailable) {
				ts.HistoryLoaded = true
			}
		})
	}

	th, _ := st.FindThread(threadID)
	isRunning := th != nil && (th.Status == protocol.ThreadStatusWorking || th.ActiveRunID != "")

	entries := buildTimelineEntries(st, threadID, th)

	stopActiveRun := func() {
		if th != nil {
			th.Status = protocol.ThreadStatusIdle
			th.ActiveRunID = ""
		}
		runBackend(st, func(ctx context.Context) error {
			return st.Backend.StopThread(ctx, protocol.ThreadStopParams{ThreadID: threadID})
		}, nil)
	}

	compactThread := func() {
		now := time.Now()
		st.ActiveMessages[threadID] = append(st.ActiveMessages[threadID], protocol.Message{
			ID:        fmt.Sprintf("msg-compact-%d", now.UnixNano()),
			ThreadID:  threadID,
			Role:      protocol.RoleSystem,
			Status:    "complete",
			Text:      "Earlier conversation turns were summarized to keep the active context window focused.",
			Parts:     []protocol.ContentPart{{Type: "compact", Text: "Context compacted"}},
			CreatedAt: now,
			UpdatedAt: now,
		})
		st.PushToast(state.ToastInfo, "Context compacted", "Earlier turns summarized.")
		runBackend(st, func(ctx context.Context) error {
			return st.Backend.Call(ctx, protocol.MethodThreadCompact, protocol.ThreadCompactParams{
				ThreadID: threadID,
			}, nil)
		}, nil)
	}

	forkCurrentThread := func() {
		forkThread(st, threadID, "")
	}

	rollbackCurrentThread := func(checkpointID string) {
		rollbackThread(st, threadID, checkpointID, func() {
			ts.HistoryLoaded = false
		})
	}

	root.Children(func() {
		// Top ambient accent wash behind the thread header and timeline.
		theme.AmbientGlow(c, p.Accent)

		// 0. Compact thread action header (title, plan mode badge, Fork & Rollback actions)
		renderThreadActionHeader(c, st, cs, th, threadID, forkCurrentThread, func() {
			rollbackCurrentThread("")
		})

		// 1. Timeline area (virtualized List + scroll-edge fade + right-edge message TOC rail + floating Jump to latest pill)
		timelineWrap := ui.Row(c.Key("chat-tl-wrap-"+threadID)).
			Grow(1).
			FillWidth().
			Clip()

		timelineWrap.Children(func() {
			listBox := ui.Column(c.Key("chat-tl-col-"+threadID)).
				Grow(1).
				FillHeight().
				Clip()

			listBox.Children(func() {
				if len(entries) == 0 {
					title := "Start the conversation"
					if th != nil && th.Title != "" {
						title = th.Title
					}
					theme.EmptyState(c, "bubble.left.and.bubble.right", title, "Send a prompt below or type / for commands and @ to reference files.", nil)
				} else {
					ui.List(c.Key("chat-list-"+threadID), &ts.ListState, len(entries)).
						ItemKey(func(i int) any {
							return entries[i].Key
						}).
						Grow(1).
						FillWidth().
						Padding(12, 16, 48, 16).
						Gap(12).
						Rows(func(row ui.ListRow) {
							entry := entries[row.Index]
							ui.Column(row.Context).
								FillWidth().
								AlignItems(ui.Center).
								Children(func() {
									ui.Column(row.Context).
										FillWidth().
										MaxWidth(768).
										Children(func() {
											renderTimelineRow(row.Context, st, ts, threadID, entry, stopActiveRun, services)
										})
								})
						})

					// Smooth Glitched scroll-edge fade directly above the floating composer
					// (omitted when a canvas background effect is active so it shines through).
					if !st.HasCanvasBackground() {
						ui.Box(c.Key("chat-scroll-edge-"+threadID)).
							Absolute().
							Bottom(0).
							Left(0).
							Right(0).
							Height(48).
							PassThrough().
							Material(glass.ScrollEdge{Bottom: true, Background: p.Canvas})
					}

					// Floating frosted Jump to latest pill when scrolled up from the end.
					if !ts.ListState.AtEnd() {
						pillWrap := ui.Row(c.Key("scroll-end-wrap-"+threadID)).
							Absolute().
							Bottom(14).
							Left(0).
							Right(0).
							Justify(ui.Center).
							PassThrough()
						pillWrap.Children(func() {
							pill := ui.ButtonBase(c.Key("scroll-end-pill-"+threadID)).
								Height(28).
								Padding(0, 12).
								Radius(theme.PillRadius).
								AlignItems(ui.Center).
								Gap(6).
								Cursor(ui.CursorPointer).
								Transition(theme.HoverFade).
								Label("Scroll to latest")
							theme.Frosted(c, pill, p).
								Shadow(0, 6, 18, 0, popoverShadowColor(p))
							if pill.Hovered() {
								pill.Background(p.SurfaceHover)
							}
							pill.OnClick(func() {
								ts.ListState.FollowEnd = true
								ts.ListState.ScrollToEnd()
							})
							pill.Children(func() {
								theme.Icon(c, "chevron.down", 11, p.TextMuted)
								ui.Text(c, "Jump to latest").FontSize(12).FontWeight(500).TextColor(p.Text).SingleLine()
							})
						})
					}
				}
			})

			// Right-edge message table of contents rail
			renderChatTOC(c, st, ts, threadID, entries, timelineWrap.Bounds().W)
		})

		// 2. Bottom dock: centered max-w-[768px] Takeovers + MessageQueue + Floating Composer + env-row
		dock := ui.Column(c.Key("chat-dock-"+threadID)).
			FillWidth().
			AlignItems(ui.Center).
			Padding(4, 16, 12, 16).
			Background(canvasBg).
			Shrink(0)

		dock.Children(func() {
			ui.Column(c.Key("chat-dock-inner-"+threadID)).
				FillWidth().
				MaxWidth(768).
				Gap(6).
				Children(func() {
					if th != nil && th.Status == protocol.ThreadStatusError && pl == nil {
						renderThreadErrorBanner(c, st, cs, th, threadID)
					}
					if pl == nil {
						renderRateLimitBanner(c, st, threadID)
					}
					renderTakeoverStack(c, st, threadID)
					renderMessageQueue(c, st, threadID)
					composerDisabled := pl != nil
					composerPlaceholder := ""
					if pl != nil {
						if pl.Failed {
							composerPlaceholder = "Setup failed — retry or dismiss above"
						} else {
							composerPlaceholder = "Setting up environment…"
						}
					}
					renderComposer(c, st, cs, composerOptions{
						KeyPrefix:   "chat-" + threadID,
						ThreadID:    threadID,
						IsHome:      false,
						IsRunning:   isRunning && pl == nil,
						Disabled:    composerDisabled,
						SubmitLabel: "Send",
						Placeholder: composerPlaceholder,
						OnSubmit: func(text string) {
							if pl != nil {
								return
							}
							sendThreadMessage(st, cs, threadID, text, cs.Attachments, isRunning)
							ts.ListState.FollowEnd = true
							ts.ListState.ScrollToEnd()
						},
						OnStop:     stopActiveRun,
						OnCompact:  compactThread,
						OnFork:     forkCurrentThread,
						OnRollback: rollbackCurrentThread,
					})
					renderComposerFooter(c, st, cs, threadID)
				})
		})
	})

	return root
}

func renderThreadActionHeader(
	c *ui.Context,
	st *state.AppState,
	cs *composerState,
	th *protocol.Thread,
	threadID string,
	onFork func(),
	onRollback func(),
) {
	p := theme.Current(c)
	tk := novaStyle(p)
	title := "Thread"
	if th != nil && strings.TrimSpace(th.Title) != "" {
		title = th.Title
	}
	inPlanMode := cs != nil && cs.PermissionMode == protocol.PermissionPlan
	if !inPlanMode && th != nil && th.PermissionMode == protocol.PermissionPlan {
		inPlanMode = true
	}

	ui.Row(c.Key("chat-hdr-"+threadID)).
		FillWidth().
		MinHeight(36).
		Padding(4, 14).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(8).
		Background(ui.Transparent).
		Shrink(0).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(7).Grow(1).Children(func() {
				renderThreadHeaderTitle(c, st, th, threadID, title)
				if inPlanMode {
					theme.Badge(c, "Plan mode", tk.Info, p.InfoSoft)
				}
			})
			if !state.IsPendingLaunchID(threadID) {
				ui.Row(c).AlignItems(ui.Center).Gap(4).Shrink(0).Children(func() {
					forkBtn := ui.ButtonBase(c.Key("chat-hdr-fork-"+threadID)).
						Height(24).
						Padding(0, 8).
						Radius(novaRadiusControl).
						AlignItems(ui.Center).
						Gap(4).
						Tooltip("Fork thread into a new conversation (/fork)").
						Label("Fork thread")
					forkFg := tk.Muted1
					if forkBtn.Hovered() {
						forkBtn.Background(tk.Secondary)
						forkFg = p.Text
					}
					forkBtn.OnClick(func() {
						if onFork != nil {
							onFork()
						}
					})
					forkBtn.Children(func() {
						theme.Icon(c, "arrow.triangle.branch", 11.5, forkFg)
						ui.Text(c, "Fork").FontSize(12).FontWeight(500).TextColor(forkFg).SingleLine()
					})

					rbBtn := ui.ButtonBase(c.Key("chat-hdr-rollback-"+threadID)).
						Height(24).
						Padding(0, 8).
						Radius(novaRadiusControl).
						AlignItems(ui.Center).
						Gap(4).
						Tooltip("Rollback workspace to latest checkpoint (/rollback)").
						Label("Rollback")
					rbFg := tk.Muted1
					if rbBtn.Hovered() {
						rbBtn.Background(tk.Secondary)
						rbFg = p.Text
					}
					rbBtn.OnClick(func() {
						if onRollback != nil {
							onRollback()
						}
					})
					rbBtn.Children(func() {
						theme.Icon(c, "arrow.uturn.backward", 11.5, rbFg)
						ui.Text(c, "Rollback").FontSize(12).FontWeight(500).TextColor(rbFg).SingleLine()
					})
				})
			}
		})
	hairlineDivider(c, tk)
}

// renderThreadHeaderTitle renders the header title. A Captain's title is
// renamed in place by double-click or its context menu's Rename….
func renderThreadHeaderTitle(c *ui.Context, st *state.AppState, th *protocol.Thread, threadID, title string) {
	p := theme.Current(c)
	if th == nil || th.Kind != protocol.ThreadKindCaptain || state.IsPendingLaunchID(threadID) {
		ui.Text(c, title).FontSize(13).FontWeight(500).TextColor(p.Text).SingleLine()
		return
	}
	if st.Rename.Editing(threadID, state.RenameSurfaceHeader) {
		theme.InlineEdit(c.Key("chat-hdr-rename-"+threadID), &st.Rename.Draft, theme.InlineEditOptions{
			Label:     "Captain name",
			MaxLength: state.MaxThreadTitleLen,
			OnCommit:  st.CommitThreadRename,
			OnCancel:  func() { st.CancelThreadRenameFor(threadID, state.RenameSurfaceHeader) },
		}).MaxWidth(420)
		return
	}
	rename := func() { st.BeginThreadRename(threadID, state.RenameSurfaceHeader) }
	el := ui.Row(c.Key("chat-hdr-title-"+threadID)).
		AlignItems(ui.Center).
		Shrink(1).
		MinWidth(0).
		Tooltip("Double-click to rename").
		Children(func() {
			ui.Text(c, title).FontSize(13).FontWeight(500).TextColor(p.Text).SingleLine()
		})
	el.PopoverMenu(func(m *ui.Menu) {
		if m.Item("Rename…").Chosen() {
			rename()
		}
	})
	if el.DoubleClicked() {
		rename()
	}
}

func buildMarkdownOptions(
	c *ui.Context,
	st *state.AppState,
	threadID string,
	p theme.Palette,
	services ui.Services,
) *markdown.Options {
	tk := novaStyle(p)
	def := markdown.DefaultTheme(c.Theme())
	def.FontSize = 13.5
	def.Text = p.Text
	def.Muted = tk.Muted1
	def.Link = tk.PrimaryInk
	def.Strong = p.Text
	def.Code = p.Text
	def.CodeBackground = tk.Secondary
	def.CodeBlockBackground = p.Panel
	def.CodeBlockBorder = tk.Border1
	def.QuoteBar = tk.Border3
	def.QuoteText = tk.Muted1
	def.TableBorder = tk.Border1
	def.TableHeader = tk.Section
	def.Checkbox = p.Accent

	return &markdown.Options{
		Theme: def,
		SelectionMenu: func(m *ui.Menu, selection func() (string, string)) {
			m.Separator()
			if m.Item("Add to chat").Chosen() {
				md, _ := selection()
				st.AddToChat(threadID, md)
			}
		},
		CodeLink: func(code string) (string, bool) {
			if ref, ok := state.ParseThreadLink(code); ok {
				return "thread:" + ref, true
			}
			if id, ok := st.ResolveKnownThreadRef(code); ok {
				return "thread:" + id, true
			}
			if looksLikeFilePath(code) {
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
			if login := in.Login(); login != "" {
				return "mention:@" + login, true
			}
			return "", false
		},
		OnLink: func(dest string) {
			if ref, ok := state.ParseThreadLink(dest); ok {
				targetID := ref
				if resolved, found := st.ResolveThreadRef(ref); found {
					targetID = resolved
				}
				st.OpenOrFocusThread(targetID)
				return
			}
			if route, ok := state.ParseNovaEntityRoute(dest); ok {
				st.Navigate(route)
				return
			}
			if cleanPath, ok := state.ParseFileLink(dest); ok {
				st.OpenPaneTab(threadID, "", state.PaneTab{
					Kind:     state.PaneFile,
					Title:    filepath.Base(cleanPath),
					Path:     cleanPath,
					Closable: true,
				})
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
			case strings.HasPrefix(dest, "http://"), strings.HasPrefix(dest, "https://"), strings.HasPrefix(dest, "mailto:"):
				services.OpenURL(dest)
			}
		},
	}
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

func looksLikeFilePath(s string) bool {
	s = strings.TrimSpace(s)
	if len(s) < 3 || len(s) > 160 || strings.ContainsAny(s, " \t\n") {
		return false
	}
	pathPart := strings.SplitN(s, ":", 2)[0]
	if !strings.Contains(pathPart, "/") && !strings.Contains(pathPart, ".") {
		return false
	}
	ext := strings.ToLower(filepath.Ext(pathPart))
	switch ext {
	case ".go", ".ts", ".tsx", ".js", ".jsx", ".rs", ".py", ".md", ".json", ".yaml", ".yml", ".sql", ".sh", ".swift", ".css", ".html":
		return true
	default:
		return false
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

	appendItemsEntries := func(keySuffix string, group []protocol.TurnItem) {
		if len(group) == 0 {
			return
		}
		var clusterBuf []protocol.TurnItem
		clusterSeq := 0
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

		for idx, it := range group {
			if it.Kind == protocol.TurnItemKindNotification {
				flushCluster()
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
			liveOut := ""
			if st != nil {
				liveOut = st.CommandOutputs[it.ID]
			}
			if _, isVisual := state.ParseHTMLVisualTurnItem(it, liveOut); isVisual {
				flushCluster()
				itemKey := it.ID
				if itemKey == "" {
					itemKey = fmt.Sprintf("%s-%d", keySuffix, idx)
				}
				entries = append(entries, timelineEntry{
					Key:        "visual-" + itemKey,
					Kind:       entryHTMLVisualCard,
					MessageIdx: -1,
					Items:      []protocol.TurnItem{it},
				})
				continue
			}
			clusterBuf = append(clusterBuf, it)
		}
		flushCluster()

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
	c *ui.Context,
	st *state.AppState,
	ts *chatViewState,
	threadID string,
	entry timelineEntry,
	onCancel func(),
	services ui.Services,
) {
	msgs := st.MessagesFor(threadID)

	switch entry.Kind {
	case entryUserMessage:
		if entry.MessageIdx >= 0 && entry.MessageIdx < len(msgs) {
			renderUserMessage(c, st, ts, threadID, entry.MessageIdx, msgs[entry.MessageIdx])
		}
	case entryCaptainBootstrap:
		if entry.MessageIdx >= 0 && entry.MessageIdx < len(msgs) {
			renderCaptainBootstrapMessage(c, ts, msgs[entry.MessageIdx])
		}
	case entryAgentMessage:
		if entry.MessageIdx >= 0 && entry.MessageIdx < len(msgs) {
			renderAgentMessage(c, st, ts, threadID, msgs[entry.MessageIdx], services)
		}
	case entryActivityCluster:
		renderActivityCluster(c, st, ts, threadID, entry.Key, entry.Items)
	case entryNotificationCard:
		if len(entry.Items) > 0 {
			renderNotificationCard(c, st, ts, entry.Key, entry.Items[0])
		}
	case entryHTMLVisualCard:
		if len(entry.Items) > 0 {
			renderHTMLVisualCard(c, st, threadID, entry.Key, entry.Items[0])
		}
	case entryDiffCard:
		renderDiffCard(c, st, threadID, entry.Key, entry.DiffPaths)
	case entryWaitingMarker:
		renderWaitingMarker(c, st, entry.Key, entry.Title, entry.Detail, onCancel)
	case entrySummaryCard:
		renderSummaryCard(c, ts, entry.Key, entry.Title, entry.Detail)
	case entryErrorRow:
		var msgID string
		if entry.MessageIdx >= 0 && entry.MessageIdx < len(msgs) {
			msgID = msgs[entry.MessageIdx].ID
		}
		renderErrorRow(c, st, threadID, entry.Key, msgID, entry.Detail)
	case entrySetupProgress:
		renderSetupProgressCard(c, st, threadID)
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

func renderSetupProgressCard(c *ui.Context, st *state.AppState, threadID string) {
	if st == nil {
		return
	}
	pl := st.PendingLaunch(threadID)
	if pl == nil {
		return
	}
	p := threadPalette(c, st)
	tk := novaStyle(p)

	title := "Setting up workspace…"
	if pl.Failed {
		title = "Setup failed"
	} else if strings.TrimSpace(pl.HostLabel) != "" {
		title = "Setting up " + strings.TrimSpace(pl.HostLabel) + "…"
	}

	cardBG := tk.Card
	cardBorder := tk.Border1
	if pl.Failed {
		cardBG = p.DangerSoft
		cardBorder = tk.Destructive.Alpha(0.45)
	}

	var elapsedText string
	if !pl.StartedAt.IsZero() {
		now := c.Now()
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

	card := ui.Column(c.Key("setup-progress-card-"+threadID)).
		FillWidth().
		Padding(14, 16).
		Gap(10).
		Radius(novaRadiusCard).
		Background(cardBG).
		Border(0.5, cardBorder)
	if !pl.Failed {
		theme.Frosted(c, card, p)
	}

	card.Children(func() {
		// Header row: spinner/warning + title + elapsed time
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Grow(1).Children(func() {
				if pl.Failed {
					theme.Icon(c, "exclamationmark.triangle", 15, tk.Destructive).Shrink(0)
					ui.Text(c, title).FontSize(13.5).FontWeight(600).TextColor(tk.Destructive).SingleLine()
				} else {
					theme.Spinner(c, 14, p.AccentInk)
					ui.Text(c, title).FontSize(13.5).FontWeight(600).TextColor(p.Text).SingleLine()
				}
			})
			if elapsedText != "" {
				ui.Text(c, elapsedText).
					FontSize(11.5).
					TextColor(p.TextMuted).
					Font("monospace").
					FontFeatures("tnum").
					SingleLine().
					Shrink(0)
			}
		})

		// Subtle metadata chips (host, project, branch, model)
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
			ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(6).Children(func() {
				for idx, chip := range chips {
					ui.Row(c.Key(fmt.Sprintf("setup-chip-%s-%d", threadID, idx))).
						Padding(2, 8).
						Radius(theme.PillRadius).
						Background(tk.Secondary).
						Border(0.5, tk.Border1).
						AlignItems(ui.Center).
						Children(func() {
							ui.Text(c, chip).FontSize(11).FontWeight(500).TextColor(p.TextMuted).SingleLine()
						})
				}
			})
		}

		// Ordered setup steps
		if len(pl.Steps) > 0 {
			ui.Column(c.Key("setup-steps-"+threadID)).FillWidth().Gap(8).Children(func() {
				for _, step := range pl.Steps {
					s := step
					ui.Row(c.Key("setup-step-"+threadID+"-"+s.Key)).
						FillWidth().
						AlignItems(ui.Start).
						Gap(9).
						Children(func() {
							// Status icon column (fixed 18x18 aligned to first line of text)
							ui.Row(c).Size(18, 18).Center().Shrink(0).Children(func() {
								switch s.Status {
								case state.LaunchStepRunning:
									theme.Spinner(c, 13, p.AccentInk)
								case state.LaunchStepDone:
									ui.Row(c).
										Size(16, 16).
										Center().
										Radius(8).
										Background(p.SuccessSoft).
										Children(func() {
											theme.Icon(c, "checkmark", 10, p.Success)
										})
								case state.LaunchStepError:
									theme.Icon(c, "exclamationmark.triangle", 13.5, tk.Destructive)
								default:
									ui.Box(c).Size(8, 8).Radius(4).Border(1.2, p.TextFaint)
								}
							})

							// Label + muted detail underneath
							lblColor := p.TextFaint
							lblWeight := 450
							switch s.Status {
							case state.LaunchStepRunning:
								lblColor = p.Text
								lblWeight = 550
							case state.LaunchStepDone:
								lblColor = p.TextSecondary
							case state.LaunchStepError:
								lblColor = tk.Destructive
								lblWeight = 550
							}
							ui.Column(c).Grow(1).Gap(2).Children(func() {
								ui.Text(c, s.Label).FontSize(12.5).FontWeight(lblWeight).TextColor(lblColor)
								if detail := strings.TrimSpace(s.Detail); detail != "" {
									ui.Text(c, detail).FontSize(11.5).TextColor(p.TextMuted)
								}
							})

							// Optional step duration when completed
							if s.Status == state.LaunchStepDone && !s.StartedAt.IsZero() && !s.EndedAt.IsZero() {
								ms := s.EndedAt.Sub(s.StartedAt).Milliseconds()
								if ms > 0 {
									ui.Text(c, formatDurationMs(ms)).
										FontSize(11).
										TextColor(p.TextFaint).
										Font("monospace").
										FontFeatures("tnum").
										SingleLine().
										Shrink(0)
								}
							}
						})
				}
			})
		}

		// Failure error details + recovery hint + Retry/Dismiss buttons
		if pl.Failed {
			hairlineDivider(c, tk)
			errText := strings.TrimSpace(pl.Error)
			if errText == "" {
				errText = "Setup could not be completed."
			}
			ui.Text(c, errText).FontSize(12.5).TextColor(p.Text)
			ui.Text(c, state.ErrorRecoveryHint(errText)).FontSize(12).TextColor(p.TextSecondary)

			pendingID := pl.ID
			retryFn := pl.RetryFn
			ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(8).Children(func() {
				if retryFn != nil {
					retryBtn := ui.ButtonBase(c.Key("setup-retry-"+pendingID)).
						Height(28).
						Padding(0, 12).
						Radius(novaRadiusControl).
						Background(tk.Card).
						Border(0.5, tk.Border2).
						AlignItems(ui.Center).
						Gap(5).
						Cursor(ui.CursorPointer).
						Label("Retry")
					if retryBtn.Hovered() {
						retryBtn.Background(tk.CardHover)
					}
					retryBtn.OnClick(func() {
						retryFn()
					})
					retryBtn.Children(func() {
						refreshIcon(c, 12, p.Text)
						ui.Text(c, "Retry").FontSize(12).FontWeight(500).TextColor(p.Text).SingleLine()
					})
				}

				dismissBtn := ui.ButtonBase(c.Key("setup-dismiss-"+pendingID)).
					Height(28).
					Padding(0, 12).
					Radius(novaRadiusControl).
					Background(tk.Destructive.Alpha(0.14)).
					Border(0.5, tk.Destructive.Alpha(0.45)).
					AlignItems(ui.Center).
					Gap(5).
					Cursor(ui.CursorPointer).
					Label("Dismiss")
				if dismissBtn.Hovered() {
					dismissBtn.Background(tk.Destructive.Alpha(0.24))
				}
				dismissBtn.OnClick(func() {
					st.DismissPendingLaunch(pendingID)
				})
				dismissBtn.Children(func() {
					theme.Icon(c, "xmark", 11.5, tk.Destructive)
					ui.Text(c, "Dismiss").FontSize(12).FontWeight(500).TextColor(tk.Destructive).SingleLine()
				})
			})
		}
	})
}

func renderCaptainBootstrapMessage(c *ui.Context, ts *chatViewState, msg protocol.Message) {
	p := theme.Current(c)
	tk := novaStyle(p)
	key := msg.ID
	if key == "" {
		key = "bootstrap"
	}
	open := ts != nil && ts.ExpandedBootstrap[key]

	toggleText := "✦ Captain initialized · Show instructions ▸"
	if open {
		toggleText = "✦ Captain initialized · Hide instructions ▾"
	}

	ui.Column(c.Key("cap-boot-"+key)).
		FillWidth().
		Gap(6).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				pill := ui.ButtonBase(c.Key("cap-boot-toggle-"+key)).
					Height(26).
					Padding(0, 10).
					Radius(theme.PillRadius).
					Background(tk.Section).
					Border(0.5, tk.Border1).
					AlignItems(ui.Center).
					Gap(6).
					Cursor(ui.CursorPointer).
					Transition(theme.HoverFade).
					Label(toggleText)
				fg := tk.Muted2
				if pill.Hovered() {
					pill.Background(tk.Secondary)
					fg = p.Text
				}
				pill.OnClick(func() {
					if ts != nil {
						if ts.ExpandedBootstrap == nil {
							ts.ExpandedBootstrap = make(map[string]bool)
						}
						ts.ExpandedBootstrap[key] = !open
					}
				})
				pill.Children(func() {
					ui.Text(c, toggleText).
						FontSize(11.5).
						FontWeight(500).
						TextColor(fg).
						SingleLine()
				})
			})

			if open {
				body := strings.TrimSpace(msg.Text)
				if body == "" {
					for _, pt := range msg.Parts {
						if t := strings.TrimSpace(pt.Text); t != "" {
							body = t
							break
						}
					}
				}
				if body != "" {
					ui.Column(c.Key("cap-boot-body-"+key)).
						FillWidth().
						Padding(10, 12).
						Radius(novaRadiusCard).
						Background(tk.Section).
						Border(0.5, tk.Border1).
						Children(func() {
							ui.Text(c, body).
								FontSize(12).
								LineHeight(1.45).
								TextColor(tk.Muted1)
						})
				}
			}
		})
}

func renderUserMessage(c *ui.Context, st *state.AppState, ts *chatViewState, threadID string, msgIdx int, msg protocol.Message) {
	p := theme.Current(c)
	tk := novaStyle(p)
	isEditing := ts.EditingMsgID == msg.ID

	totalVersions := max(msg.VersionCount, len(msg.Versions))
	activeVer := msg.ActiveVersion
	if totalVersions > 1 {
		if activeVer < 1 {
			activeVer = 1
		}
		if activeVer > totalVersions {
			activeVer = totalVersions
		}
	}

	// Nova 0.10.0 User Message: RIGHT-ALIGNED inside max-w-3xl, max-w-[77%],
	// bg-secondary fill, 8px radius, NO border, 13.5px text, subtle actions below.
	ui.Column(c.Key("umsg-"+msg.ID)).
		FillWidth().
		AlignItems(ui.End).
		Gap(4).
		Children(func() {
			if isEditing {
				applyCardChrome(
					ui.Column(c.Key("umsg-edit-card-"+msg.ID)).
						FillWidth().
						Padding(10, 12).
						Gap(8),
					tk,
				).Children(func() {
					ui.TextArea(c.Key("umsg-editor-"+msg.ID), &ts.EditDraft).
						FillWidth().
						Lines(2, 6).
						FontSize(13.5)
					ui.Row(c).FillWidth().Justify(ui.End).Gap(6).Children(func() {
						ui.Button(c.Key("umsg-edit-cancel-"+msg.ID), "Cancel").
							Height(28).
							Radius(novaRadiusControl).
							FontSize(12).
							OnClick(func() {
								ts.EditingMsgID = ""
								ts.EditDraft = ""
							})
						ui.PrimaryButton(c.Key("umsg-edit-save-"+msg.ID), "Save & Branch").
							Height(28).
							Padding(0, 12).
							Radius(novaRadiusControl).
							FontSize(12).
							OnClick(func() {
								saveEditedMessage(st, threadID, msgIdx, strings.TrimSpace(ts.EditDraft))
								ts.EditingMsgID = ""
								ts.EditDraft = ""
							})
					})
				})
				return
			}

			// Right-aligned borderless bg-secondary user bubble capped at 77% width.
			ui.Column(c.Key("umsg-bubble-"+msg.ID)).
				MaxWidthPercent(77).
				Padding(8, 12).
				Gap(6).
				Radius(novaRadiusCard).
				Background(tk.Secondary).
				Children(func() {
					if strings.TrimSpace(msg.Text) != "" {
						markdown.View(c.Key("umsg-md-"+msg.ID), ts.UserMarkdown.Text(msg.ID, msg.Text), ts.UserMarkdownOpts)
					}

					// Image thumbnails, then chips for the other attachments
					var chips []protocol.Attachment
					thumbs := map[string]*ui.Bitmap{}
					for _, att := range msg.Attachments {
						if thumb := sentAttachmentThumb(st, att); thumb != nil {
							thumbs[att.ID] = thumb
						} else {
							chips = append(chips, att)
						}
					}
					if len(thumbs) > 0 {
						ui.Row(c).Wrap().Gap(6).Children(func() {
							for _, att := range msg.Attachments {
								if thumb := thumbs[att.ID]; thumb != nil {
									renderSentAttachmentThumb(c, st, threadID, "umsg-thumb-"+msg.ID+"-"+att.ID, att, thumb, tk)
								}
							}
						})
					}
					if len(chips) > 0 {
						ui.Row(c).Wrap().Gap(6).Children(func() {
							for _, att := range chips {
								a := att
								chip := ui.ButtonBase(c.Key("umsg-att-"+msg.ID+"-"+a.ID)).
									Padding(2, 7).
									Radius(novaRadiusControl).
									Background(tk.Card).
									Border(0.5, tk.Border1).
									AlignItems(ui.Center).
									Gap(4).
									Label(a.Filename)
								if chip.Hovered() {
									chip.Background(tk.CardHover)
								}
								chip.OnClick(func() { openAttachmentPane(st, threadID, a) })
								chip.Children(func() {
									theme.Icon(c, "doc.text", 11, tk.Muted1)
									ui.Text(c, a.Filename).FontSize(11.5).TextColor(p.Text).SingleLine()
								})
							}
						})
					}
				})

			if msg.SteerPending {
				renderPendingSteer(c, st, threadID, msg.ID)
			}

			// Subtle right-aligned action strip below the bubble
			ui.Row(c.Key("umsg-actions-"+msg.ID)).
				AlignItems(ui.Center).
				Gap(4).
				Padding(0, 2).
				Children(func() {
					if !msg.CreatedAt.IsZero() {
						ui.Text(c, msg.CreatedAt.Format("15:04")).
							FontSize(11).
							TextColor(tk.Muted3).
							FontFeatures("tnum").
							SingleLine()
					}

					// Branch version switcher < 1/2 >
					if totalVersions > 1 {
						prevBtn := ui.ButtonBase(c.Key("ver-prev-"+msg.ID)).
							Size(20, 20).
							Center().
							Radius(4).
							Disabled(activeVer <= 1).
							Label("Previous version")
						if prevBtn.Hovered() && activeVer > 1 {
							prevBtn.Background(tk.Secondary)
						}
						prevBtn.OnClick(func() {
							switchMessageVersion(st, threadID, msgIdx, activeVer-1)
						})
						prevBtn.Children(func() {
							theme.Icon(c, "chevron.left", 10, tk.Muted2)
						})

						ui.Text(c, fmt.Sprintf("%d/%d", activeVer, totalVersions)).
							FontSize(11).
							FontWeight(500).
							TextColor(tk.Muted1).
							FontFeatures("tnum").
							SingleLine()

						nextBtn := ui.ButtonBase(c.Key("ver-next-"+msg.ID)).
							Size(20, 20).
							Center().
							Radius(4).
							Disabled(activeVer >= totalVersions).
							Label("Next version")
						if nextBtn.Hovered() && activeVer < totalVersions {
							nextBtn.Background(tk.Secondary)
						}
						nextBtn.OnClick(func() {
							switchMessageVersion(st, threadID, msgIdx, activeVer+1)
						})
						nextBtn.Children(func() {
							theme.Icon(c, "chevron.right", 10, tk.Muted2)
						})
					}

					if strings.TrimSpace(msg.Text) != "" {
						copied := ts.CopiedMsgID == msg.ID
						copyBtn := ui.ButtonBase(c.Key("umsg-copy-"+msg.ID)).
							Height(20).
							Padding(0, 6).
							Radius(4).
							AlignItems(ui.Center).
							Label("Copy your message")
						copyFg := tk.Muted2
						copyLbl := "Copy"
						if copied {
							copyFg = tk.Success
							copyLbl = "Copied"
						} else if copyBtn.Hovered() {
							copyBtn.Background(tk.Secondary)
							copyFg = p.Text
						}
						copyBtn.OnClick(func() {
							c.Services().WriteClipboard(msg.Text)
							ts.CopiedMsgID = msg.ID
							st.PushToast(state.ToastSuccess, "Copied", "Message copied to clipboard.")
						})
						copyBtn.Children(func() {
							ui.Text(c, copyLbl).FontSize(11).TextColor(copyFg).SingleLine()
						})
					}

					if !state.IsPendingLaunchID(threadID) {
						editBtn := ui.ButtonBase(c.Key("umsg-edit-"+msg.ID)).
							Height(20).
							Padding(0, 6).
							Radius(4).
							AlignItems(ui.Center).
							Label("Edit")
						editFg := tk.Muted2
						if editBtn.Hovered() {
							editBtn.Background(tk.Secondary)
							editFg = p.Text
						}
						editBtn.OnClick(func() {
							ts.EditingMsgID = msg.ID
							ts.EditDraft = msg.Text
						})
						editBtn.Children(func() {
							ui.Text(c, "Edit").FontSize(11).TextColor(editFg).SingleLine()
						})

						retryBtn := ui.ButtonBase(c.Key("umsg-retry-"+msg.ID)).
							Height(20).
							Padding(0, 6).
							Radius(4).
							AlignItems(ui.Center).
							Label("Retry")
						retryFg := tk.Muted2
						if retryBtn.Hovered() {
							retryBtn.Background(tk.Secondary)
							retryFg = p.Text
						}
						retryBtn.OnClick(func() {
							retryMessage(st, threadID, msg.ID)
						})
						retryBtn.Children(func() {
							ui.Text(c, "Retry").FontSize(11).TextColor(retryFg).SingleLine()
						})

						forkMsgBtn := ui.ButtonBase(c.Key("umsg-fork-"+msg.ID)).
							Height(20).
							Padding(0, 6).
							Radius(4).
							AlignItems(ui.Center).
							Tooltip("Fork thread from this message").
							Label("Fork from " + msg.ID)
						forkFg := tk.Muted2
						if forkMsgBtn.Hovered() {
							forkMsgBtn.Background(tk.Secondary)
							forkFg = p.Text
						}
						forkMsgBtn.OnClick(func() {
							forkThread(st, threadID, msg.ID)
						})
						forkMsgBtn.Children(func() {
							ui.Text(c, "Fork here").FontSize(11).TextColor(forkFg).SingleLine()
						})
					}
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

	msgID := msg.ID
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodMessageSwitchVer, protocol.MessageSwitchVersionParams{
			ThreadID:  threadID,
			MessageID: msgID,
			Version:   newVersion,
		}, nil)
	}, nil)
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

	msgID := msg.ID
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodMessageEdit, protocol.MessageEditParams{
			ThreadID:  threadID,
			MessageID: msgID,
			Text:      newText,
		}, nil)
	}, nil)
}

func retryMessage(st *state.AppState, threadID, msgID string) {
	delete(st.ThreadErrors, threadID)
	st.SetThreadStatus(threadID, protocol.ThreadStatusWorking)
	st.PushToast(state.ToastInfo, "Retrying turn", "Regenerating assistant response.")
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodMessageRetry, protocol.MessageRetryParams{
			ThreadID:  threadID,
			MessageID: msgID,
		}, nil)
	}, nil)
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
	sendThreadMessage(st, cs, threadID, prompt, nil, false)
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
	c *ui.Context,
	st *state.AppState,
	cs *composerState,
	th *protocol.Thread,
	threadID string,
) {
	p := threadPalette(c, st)
	tk := novaStyle(p)
	isCaptain := th != nil && th.Kind == protocol.ThreadKindCaptain

	title := "Thread error"
	deleteLabel := "Delete Thread"
	if isCaptain {
		title = "Captain failed"
		deleteLabel = "Delete Captain"
	}

	errMsg := ""
	if th != nil {
		errMsg = st.ThreadErrorMessage(*th)
	}
	detail := errMsg
	if detail == "" {
		detail = "The last run exited with an error."
	}
	hint := state.ErrorRecoveryHint(errMsg)
	needsModels := state.ErrorNeedsModelsSettings(errMsg)

	ui.Column(c.Key("chat-err-banner-"+threadID)).
		FillWidth().
		Padding(12, 14).
		Gap(8).
		Radius(novaRadiusCard).
		Background(p.DangerSoft).
		Border(0.5, tk.Destructive.Alpha(0.45)).
		Shrink(0).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(7).Children(func() {
				theme.Icon(c, "exclamationmark.triangle", 15, tk.Destructive).Shrink(0)
				ui.Text(c, title).FontSize(13).FontWeight(600).TextColor(tk.Destructive).SingleLine()
			})

			ui.Text(c, detail).FontSize(12.5).TextColor(p.Text)
			ui.Text(c, hint).FontSize(12).TextColor(p.TextSecondary)

			ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(8).Children(func() {
				retryBtn := ui.ButtonBase(c.Key("chat-err-retry-"+threadID)).
					Height(28).
					Padding(0, 10).
					Radius(novaRadiusControl).
					Background(tk.Card).
					Border(0.5, tk.Border2).
					AlignItems(ui.Center).
					Gap(5).
					Cursor(ui.CursorPointer).
					Label("Retry")
				if retryBtn.Hovered() {
					retryBtn.Background(tk.CardHover)
				}
				retryBtn.OnClick(func() {
					retryFailedThread(st, cs, th, threadID)
				})
				retryBtn.Children(func() {
					refreshIcon(c, 12, p.Text)
					ui.Text(c, "Retry").FontSize(12).FontWeight(500).TextColor(p.Text).SingleLine()
				})

				if needsModels {
					modelsBtn := ui.ButtonBase(c.Key("chat-err-models-"+threadID)).
						Height(28).
						Padding(0, 10).
						Radius(novaRadiusControl).
						Background(tk.Card).
						Border(0.5, tk.Border2).
						AlignItems(ui.Center).
						Gap(5).
						Cursor(ui.CursorPointer).
						Label("Models & Providers")
					if modelsBtn.Hovered() {
						modelsBtn.Background(tk.CardHover)
					}
					modelsBtn.OnClick(func() {
						st.Navigate(state.Route{Kind: state.RouteSettings, Section: "models"})
					})
					modelsBtn.Children(func() {
						theme.Icon(c, "gearshape", 12, p.Text)
						ui.Text(c, "Models & Providers").FontSize(12).FontWeight(500).TextColor(p.Text).SingleLine()
					})
				}

				delBtn := ui.ButtonBase(c.Key("chat-err-delete-"+threadID)).
					Height(28).
					Padding(0, 10).
					Radius(novaRadiusControl).
					Background(tk.Destructive.Alpha(0.14)).
					Border(0.5, tk.Destructive.Alpha(0.45)).
					AlignItems(ui.Center).
					Gap(5).
					Cursor(ui.CursorPointer).
					Label(deleteLabel)
				if delBtn.Hovered() {
					delBtn.Background(tk.Destructive.Alpha(0.24))
				}
				delBtn.OnClick(func() {
					deleteFailedThread(st, th, threadID)
				})
				delBtn.Children(func() {
					theme.Icon(c, "trash", 12, tk.Destructive)
					ui.Text(c, deleteLabel).FontSize(12).FontWeight(500).TextColor(tk.Destructive).SingleLine()
				})
			})
		})
}

func renderAgentMessage(
	c *ui.Context,
	st *state.AppState,
	ts *chatViewState,
	threadID string,
	msg protocol.Message,
	services ui.Services,
) {
	p := theme.Current(c)
	tk := novaStyle(p)
	streaming := msg.Status == "streaming"

	// Nova 0.10.0 Assistant Message: LEFT-ALIGNED, flat unboxed markdown with
	// quiet copy/metadata actions below (no card wrapper or border).
	row := ui.Column(c.Key("amsg-" + msg.ID))
	// A row mounted fresh (thread opened, switched back to, or scrolled into
	// view) shows the text a streaming message already has at once; only text
	// arriving while the row stays mounted is revealed.
	live := ui.Local(row, liveRevealKey{}, func() bool { return false })
	row.
		FillWidth().
		Padding(6, 0).
		Gap(8).
		Children(func() {
			// Optional collapsible Reasoning / Thinking block
			if strings.TrimSpace(msg.Reasoning) != "" {
				reasonKey := msg.ID
				if reasonKey == "" {
					reasonKey = "reasoning"
				}
				ui.Collapsible(c.Key("amsg-reason-"+reasonKey), "Thinking", ts.reasonOpenPtr(reasonKey), func() {
					ui.Column(c).
						FillWidth().
						Padding(8, 12).
						Radius(novaRadiusCard).
						Background(tk.Card).
						Border(0.5, tk.Border1).
						Children(func() {
							ui.Text(c, msg.Reasoning).FontSize(12.5).TextColor(tk.Muted1)
						})
				})
			}

			// Flat unboxed Markdown body. Stream and View share one key so a
			// settling message finishes its reveal in place, and a fresh row
			// starts with View so existing text is not replayed.
			if msg.Text != "" {
				mdKey := c.Key("md-" + msg.ID)
				if streaming && *live {
					markdown.Stream(mdKey, msg.Text, ts.MarkdownOpts).FillWidth()
				} else {
					markdown.View(mdKey, msg.Text, ts.MarkdownOpts).FillWidth()
				}
			}
			if streaming {
				*live = true
			}

			// Clickable file & PR chips extracted from message Parts
			var refChips []protocol.ContentPart
			for _, pt := range msg.Parts {
				if pt.Path != "" || pt.Type == "drive_ref" || pt.Type == "diff_ref" || pt.Type == "mention" {
					refChips = append(refChips, pt)
				}
			}
			if len(refChips) > 0 {
				ui.Row(c.Key("amsg-chips-"+msg.ID)).FillWidth().Wrap().Gap(6).Children(func() {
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
						chip := ui.ButtonBase(c.Key(fmt.Sprintf("amsg-chip-%s-%d", msg.ID, i))).
							Height(24).
							Padding(0, 8).
							Radius(novaRadiusControl).
							Background(tk.Card).
							Border(0.5, tk.Border1).
							AlignItems(ui.Center).
							Gap(5).
							Label(lbl)
						if chip.Hovered() {
							chip.Background(tk.Secondary).Border(0.5, tk.Border2)
						}
						chip.OnClick(func() {
							switch part.Type {
							case "diff_ref":
								st.OpenPaneTab(threadID, "", state.PaneTab{Kind: state.PaneDiffs, Title: "Diffs", Path: part.Path, Closable: true})
							case "drive_ref":
								st.OpenPaneTab(threadID, "", state.PaneTab{Kind: state.PaneDriveFile, Title: filepath.Base(lbl), ResourceID: part.VolumeID, Path: part.Path, Closable: true})
							default:
								st.OpenPaneTab(threadID, "", state.PaneTab{Kind: state.PaneFile, Title: filepath.Base(lbl), Path: part.Path, Closable: true})
							}
						})
						chip.Children(func() {
							theme.Icon(c, icon, 11.5, tk.Muted1)
							ui.Text(c, lbl).Font("monospace").FontSize(11.5).TextColor(p.Text).SingleLine()
						})
					}
				})
			}

			// Quiet footer strip below assistant response: Copy / streaming / model & tokens
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
				if strings.TrimSpace(msg.Text) != "" {
					copied := ts.CopiedMsgID == msg.ID
					copyLbl := "Copy"
					if copied {
						copyLbl = "Copied"
					}
					copyBtn := ui.ButtonBase(c.Key("amsg-copy-"+msg.ID)).
						Height(24).
						Padding(0, 7).
						Radius(novaRadiusControl).
						AlignItems(ui.Center).
						Gap(4).
						Label("Copy message")
					fg := tk.Muted2
					if copied {
						fg = tk.Success
					} else if copyBtn.Hovered() {
						copyBtn.Background(tk.Secondary)
						fg = p.Text
					}
					copyBtn.OnClick(func() {
						services.WriteClipboard(msg.Text)
						ts.CopiedMsgID = msg.ID
						st.PushToast(state.ToastSuccess, "Copied", "Message copied to clipboard.")
					})
					copyBtn.Children(func() {
						icon := "doc.on.doc"
						if copied {
							icon = "checkmark"
						}
						theme.Icon(c, icon, 11.5, fg)
						ui.Text(c, copyLbl).FontSize(11.5).TextColor(fg).SingleLine()
					})

					quoteBtn := ui.ButtonBase(c.Key("amsg-quote-"+msg.ID)).
						Height(24).
						Padding(0, 7).
						Radius(novaRadiusControl).
						AlignItems(ui.Center).
						Gap(4).
						Label("Add message to chat")
					quoteFg := tk.Muted2
					if quoteBtn.Hovered() {
						quoteBtn.Background(tk.Secondary)
						quoteFg = p.Text
					}
					quoteBtn.OnClick(func() {
						st.AddToChat(threadID, msg.Text)
					})
					quoteBtn.Children(func() {
						theme.Icon(c, "text.quote", 11.5, quoteFg)
						ui.Text(c, "Add to chat").FontSize(11.5).TextColor(quoteFg).SingleLine()
					})
				}

				if streaming {
					theme.ThinkingDots(c, 8, tk.PrimaryInk)
				}
				if msg.Status == "aborted" {
					theme.Badge(c, "Stopped", tk.WarningFg, p.WarningSoft)
				}

				if msg.ModelID != "" {
					ui.Text(c, modelDisplayName(st, "", msg.ModelID)).
						FontSize(11.5).
						TextColor(tk.Muted3).
						SingleLine()
				}
				if msg.Usage != nil && msg.Usage.TotalTokens > 0 {
					ui.Text(c, formatCompactTokens(msg.Usage.TotalTokens)+" tok").
						FontSize(11).
						TextColor(tk.Muted3).
						FontFeatures("tnum").
						SingleLine()
				}
			})
		})
}

func renderActivityCluster(
	c *ui.Context,
	st *state.AppState,
	ts *chatViewState,
	threadID, clusterKey string,
	items []protocol.TurnItem,
) {
	p := theme.Current(c)
	tk := novaStyle(p)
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
	expanded := ts != nil && ts.ExpandedCluster[clusterKey]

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

	ui.Column(c.Key(clusterKey)).
		FillWidth().
		Gap(4).
		Children(func() {
			// Nova ActivityLine: full-width centered rule-flanked disclosure row.
			ui.Row(c.Key(clusterKey+"-line")).
				FillWidth().
				AlignItems(ui.Center).
				Gap(12).
				Children(func() {
					ui.Box(c).Grow(1).Height(0.5).Background(tk.Border2)

					hdr := ui.ButtonBase(c.Key(clusterKey+"-hdr")).
						Height(24).
						Padding(0, 8).
						Radius(novaRadiusControl).
						AlignItems(ui.Center).
						Gap(6).
						Shrink(0).
						Label(summary)
					fg := tk.Muted2
					if hdr.Hovered() {
						hdr.Background(tk.Secondary)
						fg = p.Text
					}
					hdr.OnClick(func() {
						if ts != nil {
							if ts.ExpandedCluster == nil {
								ts.ExpandedCluster = make(map[string]bool)
							}
							ts.ExpandedCluster[clusterKey] = !expanded
						}
					})
					hdr.Children(func() {
						switch {
						case runningCount > 0:
							theme.Spinner(c, 12, tk.PrimaryInk)
						case failedCount > 0:
							theme.Icon(c, "exclamationmark.triangle", 12, tk.Destructive)
						default:
							theme.Icon(c, "checkmark", 11.5, tk.Muted2)
						}
						ui.Text(c, summary).FontSize(12).TextColor(fg).FontFeatures("tnum").SingleLine()
						chev := "chevron.right"
						if expanded {
							chev = "chevron.down"
						}
						theme.Icon(c, chev, 10, tk.Muted3)
					})

					ui.Box(c).Grow(1).Height(0.5).Background(tk.Border2)
				})

			if expanded {
				ui.Column(c.Key(clusterKey+"-items")).
					FillWidth().
					Padding(2, 0).
					Gap(2).
					Children(func() {
						for _, item := range items {
							renderToolRow(c, st, ts, threadID, item)
						}
					})
			}
		})
}

func renderToolRow(c *ui.Context, st *state.AppState, ts *chatViewState, threadID string, item protocol.TurnItem) {
	p := theme.Current(c)
	tk := novaStyle(p)
	title := item.Title
	if title == "" {
		title = item.ToolName
	}
	if title == "" {
		title = string(item.Kind)
	}

	liveOut := st.CommandOutputs[item.ID]
	if liveOut == "" {
		liveOut = item.OutputPreview
	}
	hasOutput := liveOut != "" || item.Error != "" || item.JournalLength > 0
	showOut := ts != nil && ts.ExpandedToolOut[item.ID]

	// Nova TimelineRow: compact 28px unboxed row with expandable Card 8px mono output panel.
	ui.Column(c.Key("trow-"+item.ID)).
		FillWidth().
		Gap(4).
		Children(func() {
			row := ui.Row(c).
				FillWidth().
				MinHeight(28).
				Padding(2, 6).
				Radius(novaRadiusControl).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(8)
			titleFg := tk.Muted1
			if row.Hovered() {
				row.Background(tk.Secondary)
				titleFg = p.Text
			}
			row.Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Grow(1).Children(func() {
					if item.Phase == protocol.TurnPhaseForming || item.Phase == protocol.TurnPhaseRunning {
						theme.Spinner(c, 13, tk.PrimaryInk)
					} else {
						icon, col := toolKindMeta(item.Kind, item.Phase, p)
						theme.Icon(c, icon, 13, col)
					}
					ui.Text(c, title).FontSize(13).FontWeight(500).TextColor(titleFg).SingleLine()
					if item.InputSummary != "" {
						ui.Text(c, item.InputSummary).Font("monospace").FontSize(11.5).TextColor(tk.Muted2).SingleLine()
					}
				})

				ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
					if item.DurationMs > 0 {
						ui.Text(c, formatDurationMs(item.DurationMs)).
							FontSize(11.5).
							TextColor(tk.Muted2).
							FontFeatures("tnum").
							SingleLine()
					}
					if item.ExitCode != nil {
						ecFg, ecBg := tk.Success, p.SuccessSoft
						if *item.ExitCode != 0 {
							ecFg, ecBg = tk.Destructive, p.DangerSoft
						}
						theme.Badge(c, "exit "+strconv.Itoa(*item.ExitCode), ecFg, ecBg)
					} else if item.Phase == protocol.TurnPhaseFailed || item.Phase == protocol.TurnPhaseRunning {
						phaseFg, phaseBg := toolPhaseColors(item.Phase, p)
						theme.Badge(c, string(item.Phase), phaseFg, phaseBg)
					}
					if hasOutput {
						lbl := "Output"
						if showOut {
							lbl = "Hide"
						}
						btn := ui.ButtonBase(c.Key("trow-out-btn-"+item.ID)).
							Height(22).
							Padding(0, 6).
							Radius(novaRadiusControl).
							AlignItems(ui.Center).
							Gap(3).
							Label(lbl + " " + title)
						btnFg := tk.Muted2
						if btn.Hovered() {
							btn.Background(tk.Secondary)
							btnFg = p.Text
						}
						btn.OnClick(func() {
							if ts != nil {
								if ts.ExpandedToolOut == nil {
									ts.ExpandedToolOut = make(map[string]bool)
								}
								ts.ExpandedToolOut[item.ID] = !showOut
							}
						})
						btn.Children(func() {
							ui.Text(c, lbl).FontSize(11).FontWeight(500).TextColor(btnFg).SingleLine()
							chev := "chevron.right"
							if showOut {
								chev = "chevron.down"
							}
							theme.Icon(c, chev, 9.5, btnFg)
						})
					}
				})
			})

			// Touched file chips
			if len(item.TouchedPaths) > 0 {
				ui.Row(c).FillWidth().Padding(0, 6).Wrap().Gap(5).Children(func() {
					for i, tp := range item.TouchedPaths {
						path := tp
						chip := ui.ButtonBase(c.Key(fmt.Sprintf("trow-fp-%s-%d", item.ID, i))).
							Height(22).
							Padding(0, 6).
							Radius(novaRadiusControl).
							Background(tk.Card).
							Border(0.5, tk.Border1).
							AlignItems(ui.Center).
							Gap(4).
							Label("Open " + path)
						if chip.Hovered() {
							chip.Background(tk.Secondary)
						}
						chip.OnClick(func() {
							st.OpenPaneTab(threadID, "", state.PaneTab{
								Kind:     state.PaneFile,
								Title:    filepath.Base(path),
								Path:     path,
								Closable: true,
							})
						})
						chip.Children(func() {
							theme.Icon(c, "doc.text", 10.5, tk.Muted1)
							ui.Text(c, path).Font("monospace").FontSize(11).TextColor(p.Text).SingleLine()
						})
					}
				})
			}

			// Expandable live command output tail in Nova's Card 8px-radius mono panel
			if showOut {
				ui.Column(c.Key("trow-out-box-"+item.ID)).
					FillWidth().
					Padding(8, 12).
					Gap(6).
					Radius(novaRadiusCard).
					Background(tk.Card).
					Border(0.5, tk.Border1).
					Children(func() {
						displayOut := liveOut
						if displayOut == "" && item.Error != "" {
							displayOut = item.Error
						}
						if displayOut == "" {
							displayOut = "(no preview captured yet)"
						}
						outCol := tk.Muted1
						if liveOut == "" && item.Error != "" {
							outCol = tk.Destructive
						}
						ui.Text(c, displayOut).Font("monospace").FontSize(12.5).TextColor(outCol)

						if item.Error != "" && liveOut != "" {
							ui.Text(c, "Error: "+item.Error).Font("monospace").FontSize(12).TextColor(tk.Destructive)
						}

						if !ts.LoadedFullOut[item.ID] {
							loadLbl := "Load full output"
							if ts.LoadingFullOut[item.ID] {
								loadLbl = "Loading..."
							}
							ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
								ui.Button(c.Key("trow-loadfull-"+item.ID), loadLbl).
									Height(24).
									Radius(novaRadiusControl).
									FontSize(11.5).
									Disabled(ts.LoadingFullOut[item.ID]).
									OnClick(func() {
										loadFullToolOutput(st, ts, threadID, item.ID)
									})
							})
						}
					})
			}
		})
}

func loadFullToolOutput(st *state.AppState, ts *chatViewState, threadID, itemID string) {
	ts.LoadingFullOut[itemID] = true
	var res protocol.ThreadReadToolOutputResult
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodThreadReadToolOutput, protocol.ThreadReadToolOutputParams{
			ThreadID: threadID,
			ItemID:   itemID,
		}, &res)
	}, func(err error) {
		ts.LoadingFullOut[itemID] = false
		if err == nil && res.Content != "" {
			st.CommandOutputs[itemID] = res.Content
		}
		ts.LoadedFullOut[itemID] = true
	})
}

func toolKindMeta(kind protocol.TurnItemKind, phase protocol.TurnItemPhase, p theme.Palette) (string, ui.Color) {
	col := p.TextMuted
	if phase == protocol.TurnPhaseFailed {
		col = p.Danger
	} else if phase == protocol.TurnPhaseDone {
		col = p.Success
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

func toolPhaseColors(phase protocol.TurnItemPhase, p theme.Palette) (fg, bg ui.Color) {
	switch phase {
	case protocol.TurnPhaseForming:
		return p.Info, p.InfoSoft
	case protocol.TurnPhaseRunning:
		return p.Accent, p.AccentSoft
	case protocol.TurnPhaseDone:
		return p.Success, p.SuccessSoft
	case protocol.TurnPhaseFailed:
		return p.Danger, p.DangerSoft
	default:
		return p.TextMuted, p.Surface
	}
}

var notifBellSVG = ui.MustParseSVG([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round"><path d="M12 6a4 4 0 0 0-8 0c0 3.5-1.5 5-1.5 5h11S12 9.5 12 6z"/><path d="M6.7 13a1.5 1.5 0 0 0 2.6 0"/></svg>`))

// renderNotificationCard renders a dedicated collapsible Crew / Agent
// Notification Card for protocol.TurnItemKindNotification items.
func renderNotificationCard(
	c *ui.Context,
	st *state.AppState,
	ts *chatViewState,
	key string,
	item protocol.TurnItem,
) {
	p := theme.Current(c)
	tk := novaStyle(p)
	data := state.ParseNotificationTurnItem(item)

	expandKey := item.ID
	if expandKey == "" {
		expandKey = key
	}
	expanded := ts != nil && ts.ExpandedToolOut[expandKey]

	badgeFg, badgeBg := tk.Success, p.SuccessSoft
	tintBg := tk.Card
	borderCol := tk.Border2
	iconCol := tk.PrimaryInk
	switch data.StatusKind {
	case "failed":
		badgeFg, badgeBg = tk.Destructive, p.DangerSoft
		tintBg = p.DangerSoft.Alpha(0.45)
		borderCol = tk.Destructive.Alpha(0.35)
		iconCol = tk.Destructive
	case "needs_you":
		badgeFg, badgeBg = tk.PrimaryInk, p.AccentSoft
		tintBg = p.AccentSoft.Alpha(0.42)
		borderCol = p.Accent.Alpha(0.35)
		iconCol = tk.PrimaryInk
	case "working":
		badgeFg, badgeBg = tk.Info, p.InfoSoft
		tintBg = p.InfoSoft.Alpha(0.38)
		borderCol = tk.Info.Alpha(0.35)
		iconCol = tk.Info
	default:
		tintBg = p.AccentSoft.Alpha(0.22)
		borderCol = p.Accent.Alpha(0.28)
		iconCol = tk.PrimaryInk
	}

	ui.Column(c.Key(key)).
		FillWidth().
		Padding(10, 12).
		Gap(6).
		Radius(novaRadiusCard).
		Background(tintBg).
		Border(0.5, borderCol).
		Children(func() {
			hdr := ui.ButtonBase(c.Key(key+"-toggle")).
				FillWidth().
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(8).
				Cursor(ui.CursorPointer).
				Label(data.Title)
			hdr.OnClick(func() {
				if ts != nil {
					if ts.ExpandedToolOut == nil {
						ts.ExpandedToolOut = make(map[string]bool)
					}
					ts.ExpandedToolOut[expandKey] = !expanded
				}
			})
			hdr.Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(8).Grow(1).MinWidth(0).Children(func() {
					ui.Row(c).
						Size(22, 22).
						Center().
						Radius(6).
						Background(badgeBg).
						Shrink(0).
						Children(func() {
							ui.Icon(c, notifBellSVG).Size(12, 12).TextColor(iconCol)
						})
					ui.Text(c, data.Title).
						FontSize(13).
						FontWeight(600).
						TextColor(p.Text).
						SingleLine().
						Grow(1)
				})

				ui.Row(c).AlignItems(ui.Center).Gap(6).Shrink(0).Children(func() {
					theme.Badge(c, data.StatusLabel, badgeFg, badgeBg)
					chev := "chevron.right"
					if expanded {
						chev = "chevron.down"
					}
					theme.Icon(c, chev, 10.5, tk.Muted2)
				})
			})

			if !expanded {
				if data.Preview != "" {
					var previews *state.PlainPreviewCache
					if ts != nil {
						previews = &ts.NotifPreviews
					}
					ui.Text(c, previews.Text(expandKey, data.Preview)).
						FontSize(12).
						TextColor(tk.Muted1).
						SingleLine()
				}
			} else {
				var mdOpts *markdown.Options
				if ts != nil {
					mdOpts = ts.MarkdownOpts
				}
				ui.Column(c.Key(key+"-body")).
					FillWidth().
					Padding(4, 2, 2, 30).
					Gap(8).
					Children(func() {
						markdown.View(c.Key(key+"-md"), data.FullBody, mdOpts).FillWidth()

						if data.Branch != "" || data.FromThreadID != "" {
							ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Wrap().Gap(8).Children(func() {
								if data.Branch != "" {
									ui.Text(c, "Branch: "+data.Branch).
										Font("monospace").
										FontSize(11).
										TextColor(tk.Muted2).
										SingleLine()
								}
								if data.FromThreadID != "" {
									targetID := data.FromThreadID
									linkBtn := ui.ButtonBase(c.Key(key+"-open-crew")).
										Height(24).
										Padding(0, 8).
										Radius(novaRadiusControl).
										Background(p.AccentSoft).
										Border(0.5, p.Accent.Alpha(0.35)).
										AlignItems(ui.Center).
										Gap(4).
										Cursor(ui.CursorPointer).
										Label("Open crew thread")
									if linkBtn.Hovered() {
										linkBtn.Background(p.Accent.Alpha(0.22))
									}
									linkBtn.OnClick(func() {
										st.OpenOrFocusThread(targetID)
									})
									linkBtn.Children(func() {
										theme.Icon(c, "bubble.left.and.bubble.right", 11, tk.PrimaryInk)
										ui.Text(c, "Open crew thread").
											FontSize(11.5).
											FontWeight(500).
											TextColor(tk.PrimaryInk).
											SingleLine()
									})
								}
							})
						}
					})
			}
		})
}

// renderHTMLVisualCard renders an inline Interactive HTML Visual Card for
// html_render tool items whose "Open Visual" button opens the artifact
// inside the thread's PanePreview (sysweb WebView) rather than embedding a
// WebView inside the virtualized ui.List.
func renderHTMLVisualCard(
	c *ui.Context,
	st *state.AppState,
	threadID, key string,
	item protocol.TurnItem,
) {
	p := theme.Current(c)
	tk := novaStyle(p)
	liveOut := ""
	if st != nil {
		liveOut = st.CommandOutputs[item.ID]
	}
	vis, _ := state.ParseHTMLVisualTurnItem(item, liveOut)
	hasURL := strings.TrimSpace(vis.FileURL) != ""

	card := applyCardChrome(
		ui.Row(c.Key(key)).
			FillWidth().
			Padding(12, 14).
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Gap(12),
		tk,
	).Radius(novaRadiusCard).Border(0.5, p.Accent.Alpha(0.35))

	card.Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(10).Grow(1).MinWidth(0).Children(func() {
			ui.Row(c).
				Size(32, 32).
				Center().
				Radius(8).
				Background(p.AccentSoft).
				Border(0.5, p.Accent.Alpha(0.32)).
				Shrink(0).
				Children(func() {
					theme.Icon(c, "sparkles", 15, tk.PrimaryInk)
				})

			ui.Column(c).Grow(1).MinWidth(0).Gap(3).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Wrap().Gap(6).Children(func() {
					theme.Badge(c, "Interactive Visual", tk.PrimaryInk, p.AccentSoft)
					ui.Text(c, vis.Title).
						FontSize(13.5).
						FontWeight(600).
						TextColor(p.Text).
						SingleLine()
				})
				if vis.Description != "" {
					ui.Text(c, vis.Description).
						FontSize(12).
						TextColor(tk.Muted1)
				}
			})
		})

		openBtn := ui.ButtonBase(c.Key(key+"-open-visual")).
			Height(30).
			Padding(0, 14).
			Radius(theme.PillRadius).
			Background(p.Accent).
			Border(0.5, tk.PrimarySolidBorder).
			InsetShadow(0, 1, 0, 0, ui.RGBA(255, 255, 255, 0.14)).
			AlignItems(ui.Center).
			Gap(5).
			Cursor(ui.CursorPointer).
			Shrink(0).
			Label("Open Visual")
		if !hasURL {
			openBtn.Disabled(true).Opacity(0.45)
		} else if openBtn.Hovered() {
			openBtn.Background(tk.PrimarySolidHover)
		}
		openBtn.OnClick(func() {
			if hasURL {
				st.OpenVisualArtifact(threadID, vis.FileURL, vis.Title)
			}
		})
		openBtn.Children(func() {
			theme.Icon(c, "sparkles", 11.5, p.AccentText)
			ui.Text(c, "Open Visual").
				FontSize(12).
				FontWeight(600).
				TextColor(p.AccentText).
				SingleLine()
		})
	})
}

// renderDiffCard renders an inline DiffCard that jumps to the Diffs pane when clicked.
func renderDiffCard(c *ui.Context, st *state.AppState, threadID, key string, paths []string) {
	p := theme.Current(c)
	tk := novaStyle(p)
	primary := ""
	if len(paths) > 0 {
		primary = paths[0]
	}
	title := primary
	if len(paths) > 1 {
		title = fmt.Sprintf("%s +%d more", filepath.Base(primary), len(paths)-1)
	}

	card := applyCardChrome(
		ui.ButtonBase(c.Key(key)).
			FillWidth().
			Padding(10, 12).
			AlignItems(ui.Center).
			Justify(ui.SpaceBetween).
			Gap(8).
			Label("Open diff for "+title),
		tk,
	)
	if card.Hovered() {
		card.Background(tk.CardHover).Border(0.5, tk.Border2)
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
		ui.Row(c).AlignItems(ui.Center).Gap(8).Grow(1).Children(func() {
			ui.Row(c).Size(24, 24).Center().Radius(novaRadiusControl).Background(tk.DiffAddWash).Shrink(0).Children(func() {
				theme.Icon(c, "doc.on.doc", 12, tk.DiffAdd)
			})
			ui.Column(c).Grow(1).Gap(2).Children(func() {
				ui.Text(c, "Edited "+title).FontSize(13).FontWeight(500).TextColor(p.Text).SingleLine()
				ui.Text(c, "Inspect changes in Diffs pane").FontSize(11.5).TextColor(tk.Muted2).SingleLine()
			})
		})
		ui.Row(c).AlignItems(ui.Center).Gap(4).Children(func() {
			ui.Text(c, "View diff").FontSize(12).FontWeight(500).TextColor(tk.Muted1).SingleLine()
			theme.Icon(c, "chevron.right", 10.5, tk.Muted3)
		})
	})
}

func renderWaitingMarker(c *ui.Context, st *state.AppState, key, title, detail string, onCancel func()) {
	p := threadPalette(c, st)
	if strings.TrimSpace(title) == "" {
		title = "Thinking…"
	}
	ui.Row(c.Key(key)).
		FillWidth().
		Padding(4, 10).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(8).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Grow(1).MinWidth(0).Children(func() {
				dot := ui.Box(c.Key(key+"-dot")).
					Size(7, 7).
					Radius(4).
					Background(p.Accent).
					Shrink(0)
				if !c.Preferences().ReduceMotion {
					pulse := dot.Loop("thinking-dot", 1400*time.Millisecond, ui.Bounce(theme.EaseInOut))
					dot.Opacity(0.45 + 0.55*pulse)
				}
				theme.ShimmerText(c, title, 12, p.TextMuted, p.Text)
				if detail != "" {
					ui.Text(c, detail).
						FontSize(11.5).
						TextColor(p.TextFaint).
						SingleLine().
						Shrink(0)
				}
			})
			if onCancel != nil {
				cancelBtn := theme.GhostButton(c, key+"-cancel", p, false).
					Height(24).
					Padding(0, 8).
					Label("Cancel active run")
				cancelBtn.OnClick(onCancel)
				cancelBtn.Children(func() {
					ui.Text(c, "Cancel").FontSize(11.5).TextColor(p.TextMuted).SingleLine()
				})
			}
		})
}

func renderSummaryCard(c *ui.Context, ts *chatViewState, key, title, detail string) {
	p := theme.Current(c)
	tk := novaStyle(p)
	open := ts != nil && ts.ExpandedSummary[key]

	// Nova ActivityLine style: centered rule-flanked compaction divider
	ui.Column(c.Key(key)).
		FillWidth().
		Gap(6).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(12).Children(func() {
				ui.Box(c).Grow(1).Height(0.5).Background(tk.Border2)
				row := ui.ButtonBase(c.Key(key+"-toggle")).
					Height(24).
					Padding(0, 8).
					Radius(novaRadiusControl).
					AlignItems(ui.Center).
					Gap(6).
					Shrink(0).
					Label(title)
				fg := tk.Muted2
				if row.Hovered() {
					row.Background(tk.Secondary)
					fg = p.Text
				}
				row.OnClick(func() {
					if ts != nil {
						if ts.ExpandedSummary == nil {
							ts.ExpandedSummary = make(map[string]bool)
						}
						ts.ExpandedSummary[key] = !open
					}
				})
				row.Children(func() {
					theme.Icon(c, "arrow.down.right.and.arrow.up.left", 11, tk.Muted2)
					ui.Text(c, title).FontSize(12).TextColor(fg).SingleLine()
					chev := "chevron.right"
					if open {
						chev = "chevron.down"
					}
					theme.Icon(c, chev, 10, tk.Muted3)
				})
				ui.Box(c).Grow(1).Height(0.5).Background(tk.Border2)
			})
			if open && detail != "" {
				ui.Column(c).
					FillWidth().
					Padding(8, 12).
					Radius(novaRadiusCard).
					Background(tk.Card).
					Border(0.5, tk.Border1).
					Children(func() {
						ui.Text(c, detail).FontSize(12).TextColor(tk.Muted1)
					})
			}
		})
}

func renderErrorRow(c *ui.Context, st *state.AppState, threadID, key, msgID, detail string) {
	p := theme.Current(c)
	tk := novaStyle(p)
	detail = strings.TrimSpace(detail)
	if detail == "" {
		detail = "An unexpected error occurred during this run."
	}
	ui.Row(c.Key(key)).
		FillWidth().
		Padding(10, 12).
		Radius(novaRadiusCard).
		Background(p.DangerSoft).
		Border(0.5, tk.Destructive.Alpha(0.35)).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(10).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Grow(1).MinWidth(0).Children(func() {
				theme.Icon(c, "exclamationmark.triangle", 14, tk.Destructive).Shrink(0)
				ui.Text(c, detail).FontSize(12.5).TextColor(tk.Destructive).Grow(1).Basis(0)
			})
			if msgID != "" {
				ui.Button(c.Key(key+"-retry"), "Retry").
					Height(26).
					Radius(novaRadiusControl).
					FontSize(12).
					Shrink(0).
					OnClick(func() {
						retryMessage(st, threadID, msgID)
					})
			}
		})
}

// sendThreadMessage sends text with attachments, using cs for the model,
// permission and delivery settings.
func sendThreadMessage(st *state.AppState, cs *composerState, threadID, text string, attachments []composerAttachment, isRunning bool) {
	if st == nil || threadID == "" {
		return
	}
	now := time.Now()
	attIDs := make([]string, 0, len(attachments))
	var atts []protocol.Attachment
	for _, a := range attachments {
		attIDs = append(attIDs, a.ID)
		cacheSentThumb(a.ID, a.Thumb)
		atts = append(atts, protocol.Attachment{
			ID:        a.ID,
			ThreadID:  threadID,
			Filename:  a.Filename,
			LocalPath: a.Path,
			MimeType:  a.MimeType,
			Size:      a.Size,
			CreatedAt: now,
		})
	}

	delivery := "auto"
	steer := isRunning && busyDeliveryFor(st, cs, threadID) == "steer"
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
		st.QueuedMessages[threadID] = append(st.QueuedMessages[threadID], qm)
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
		st.ActiveMessages[threadID] = append(st.ActiveMessages[threadID], msg)
		if !steer {
			delete(st.ThreadErrors, threadID)
			st.SetThreadStatus(threadID, protocol.ThreadStatusWorking)
		}
	}

	perm := cs.PermissionMode
	if th, ok := st.FindThread(threadID); ok && th != nil && th.Kind == protocol.ThreadKindCaptain {
		perm = protocol.PermissionFullAccess
	}

	params := protocol.MessageSendParams{
		ThreadID:       threadID,
		Text:           text,
		AttachmentIDs:  attIDs,
		Delivery:       delivery,
		ProviderID:     cs.ProviderID,
		ModelID:        cs.ModelID,
		Effort:         cs.Effort,
		Speed:          cs.Speed,
		PermissionMode: perm,
	}
	runBackend(st, func(ctx context.Context) error {
		_, err := st.Backend.SendMessage(ctx, params)
		return err
	}, nil)
}

// pendingSteerNote is shown under a steered message the agent has not taken
// yet: providers such as Claude hold a steer until the current tool call ends.
const pendingSteerNote = "Waiting for the agent's current step to finish"

// renderPendingSteer marks a steered message the provider has not taken yet
// and offers to interrupt the running turn to deliver it now.
func renderPendingSteer(c *ui.Context, st *state.AppState, threadID, msgID string) {
	p := theme.Current(c)
	tk := novaStyle(p)
	ui.Row(c.Key("umsg-steer-pending-"+msgID)).
		AlignItems(ui.Center).
		Gap(6).
		Padding(0, 2).
		Children(func() {
			theme.Icon(c, "clock", 11, tk.Muted2)
			ui.Text(c, pendingSteerNote).
				FontSize(11.5).
				TextColor(tk.Muted2).
				SingleLine()
			btn := ui.ButtonBase(c.Key("umsg-steer-interrupt-"+msgID)).
				Height(22).
				Padding(0, 8).
				Radius(novaRadiusControl).
				Background(p.AccentSoft).
				AlignItems(ui.Center).
				Gap(4).
				Label("Interrupt now")
			if btn.Hovered() {
				btn.Background(p.Accent.Alpha(0.22))
			}
			btn.OnClick(func() {
				interruptPendingSteer(st, threadID, msgID)
			})
			btn.Children(func() {
				theme.Icon(c, "bolt", 10, tk.PrimaryInk)
				ui.Text(c, "Interrupt now").FontSize(11.5).FontWeight(500).TextColor(tk.PrimaryInk).SingleLine()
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
	}
}

func formatDurationMs(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
}
