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
	HistoryError      string
	HistoryRetryAfter time.Time
	HistoryFailures   int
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

	root := ui.Column(c.Key("chat-view-" + threadID)).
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
		// User bubbles sit on the card, so their prose reads at Text rank.
		ts.UserMarkdownOpts = buildMarkdownOptions(c, st, threadID, p, services)
		ts.UserMarkdownOpts.Theme.Text = p.Text
	}

	// Lazily load persisted thread history (messages, turn items, pending requests,
	// queued messages) from the daemon when opening a thread or reconnecting.
	// Never query the daemon for client-side pending launch placeholder IDs.
	isPending := state.IsPendingLaunchID(threadID)
	pl := st.PendingLaunch(threadID)
	if st.Connection == state.ConnConnected && ts.LastConn != state.ConnConnected {
		ts.HistoryLoaded = false
		ts.HistoryError = ""
		ts.HistoryFailures = 0
		ts.HistoryRetryAfter = time.Time{}
	}
	ts.LastConn = st.Connection
	if threadID != "" && !isPending && st.Backend != nil && st.Connection == state.ConnConnected &&
		!ts.HistoryLoaded && !ts.HistoryLoading && ts.HistoryFailures < 3 &&
		(ts.HistoryRetryAfter.IsZero() || !time.Now().Before(ts.HistoryRetryAfter)) {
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
				ts.HistoryError = ""
				ts.HistoryFailures = 0
				ts.HistoryRetryAfter = time.Time{}
				ts.HistoryHasMore = loaded.HasMore
				st.ApplyMessageList(tid, loaded)
			} else if errors.Is(err, state.ErrBackendUnavailable) {
				ts.HistoryLoaded = true
			} else {
				ts.HistoryFailures++
				ts.HistoryError = err.Error()
				backoff := min(2*time.Second<<min(ts.HistoryFailures-1, 4), 30*time.Second)
				ts.HistoryRetryAfter = time.Now().Add(backoff)
				if ts.HistoryFailures >= 3 {
					ts.HistoryLoaded = true
				}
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
			ts.HistoryError = ""
			ts.HistoryFailures = 0
			ts.HistoryRetryAfter = time.Time{}
		})
	}

	root.Children(func() {
		// The thread header sits on the panel; the timeline scrolls under it.

		// 0. Compact thread action header (title, plan mode badge, Fork & Rollback actions)
		renderThreadActionHeader(c, st, cs, th, threadID, forkCurrentThread, func() {
			rollbackCurrentThread("")
		})

		// 1. Timeline area (virtualized List + scroll-edge fade + right-edge message TOC rail + floating Jump to latest pill)
		timelineWrap := ui.Row(c.Key("chat-tl-wrap-" + threadID)).
			Grow(1).
			FillWidth().
			Clip()

		timelineWrap.Children(func() {
			listBox := ui.Column(c.Key("chat-tl-col-" + threadID)).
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
						Padding(theme.Space16, theme.Space24, 48, theme.Space24).
						Gap(theme.Space16).
						Rows(func(row ui.ListRow) {
							entry := entries[row.Index]
							ui.Column(row.Context).
								FillWidth().
								AlignItems(ui.Center).
								Children(func() {
									ui.Column(row.Context).
										FillWidth().
										MaxWidth(theme.ReadingWidth).
										Children(func() {
											renderTimelineRow(row.Context, st, ts, threadID, entry, stopActiveRun, services)
										})
								})
						})

					// Smooth Glitched scroll-edge fade directly above the floating composer
					// (omitted when a canvas background effect is active so it shines through).
					if !st.HasCanvasBackground() {
						ui.Box(c.Key("chat-scroll-edge-" + threadID)).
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
						pillWrap := ui.Row(c.Key("scroll-end-wrap-" + threadID)).
							Absolute().
							Bottom(14).
							Left(0).
							Right(0).
							Justify(ui.Center).
							PassThrough()
						pillWrap.Children(func() {
							pill := ui.ButtonBase(c.Key("scroll-end-pill-"+threadID)).
								Height(theme.SizeDefault.Height()).
								Padding(0, theme.Space12).
								AlignItems(ui.Center).
								Gap(theme.Space6).
								Cursor(ui.CursorPointer).
								Label("Scroll to latest")
							theme.PopoverSurface(pill, p).Radius(theme.PillRadius)
							if pill.Hovered() {
								pill.Background(theme.Over(p.Hover, p.Popover))
							}
							pill.Transition(theme.Enter(c, theme.EnterPop))
							pill.OnClick(func() {
								ts.ListState.FollowEnd = true
								ts.ListState.ScrollToEnd()
							})
							pill.Children(func() {
								theme.Icon(c, "arrow.down", 12, p.TextSecondary)
								theme.Label(c, theme.SmallStrong, "Jump to latest", p.Text).SingleLine()
							})
						})
					}
				}
			})

			// Right-edge message table of contents rail
			renderChatTOC(c, st, ts, threadID, entries, timelineWrap.Bounds().W)
		})

		// 2. Bottom dock in the reading column: takeovers, message queue, composer, env row.
		dock := ui.Column(c.Key("chat-dock-"+threadID)).
			FillWidth().
			AlignItems(ui.Center).
			Padding(theme.Space4, theme.Space24, theme.Space12, theme.Space24).
			Background(canvasBg).
			Shrink(0)

		dock.Children(func() {
			ui.Column(c.Key("chat-dock-inner-" + threadID)).
				FillWidth().
				MaxWidth(theme.ReadingWidth).
				Gap(theme.Space8).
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
		Height(theme.HeaderHeight).
		Padding(0, theme.Space8, 0, theme.Space16).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(theme.Space8).
		Shrink(0).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Grow(1).MinWidth(0).Children(func() {
				renderThreadHeaderTitle(c, st, th, threadID, title)
				if inPlanMode {
					theme.TonalChip(c, theme.ToneInfo, "Plan mode")
				}
			})
			if !state.IsPendingLaunchID(threadID) {
				ui.Row(c).AlignItems(ui.Center).Gap(theme.Space2).Shrink(0).Children(func() {
					ghostAction(c, "chat-hdr-fork-"+threadID, "Fork thread", "Fork", "arrow.triangle.branch", ui.Color{}, onFork).
						Tooltip("Fork thread into a new conversation (/fork)")
					ghostAction(c, "chat-hdr-rollback-"+threadID, "Rollback", "Rollback", "arrow.uturn.backward", ui.Color{}, onRollback).
						Tooltip("Rollback workspace to latest checkpoint (/rollback)")
				})
			}
		})
	hairlineDivider(c, tk)
}

// ghostAction builds a compact ghost button showing text beside an optional
// icon, named label for assistive technology and tests. A non-zero ink
// replaces the ghost text color, as for a "Copied" confirmation.
func ghostAction(c *ui.Context, key, label, text, icon string, ink ui.Color, onClick func()) ui.Element {
	p := theme.Current(c)
	b := theme.ButtonFrame(c, key, theme.ButtonGhost, theme.SizeCompact, false).Label(label)
	fg := p.TextSecondary
	if b.Hovered() || b.Pressed() {
		fg = p.Text
	}
	if ink != (ui.Color{}) {
		fg = ink
		b.TextColor(ink)
	}
	b.OnClick(func() {
		if onClick != nil {
			onClick()
		}
	})
	b.Children(func() {
		if icon != "" {
			theme.Icon(c, icon, 12, fg)
		}
		ui.Text(c, text).SingleLine()
	})
	return b
}

// hoverReveal fades el out while reveal is false. It stays built and
// focusable, so the keyboard and tests reach it; the caller reveals it while
// its message is hovered or holds the focus.
func hoverReveal(el ui.Element, reveal bool) ui.Element {
	fade := float32(1)
	if reveal {
		fade = 0
	}
	return el.AnimatePose(ui.Pose{Fade: fade}, ui.Animation{Duration: theme.MotionFast, Ease: theme.EaseOut})
}

// renderThreadHeaderTitle renders the header title. A Captain's title is
// renamed in place by double-click or its context menu's Rename….
func renderThreadHeaderTitle(c *ui.Context, st *state.AppState, th *protocol.Thread, threadID, title string) {
	p := theme.Current(c)
	if th == nil || th.Kind != protocol.ThreadKindCaptain || state.IsPendingLaunchID(threadID) {
		theme.Label(c, theme.Title, title, p.Text).SingleLine()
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
	el := ui.Row(c.Key("chat-hdr-title-" + threadID)).
		AlignItems(ui.Center).
		Shrink(1).
		MinWidth(0).
		Tooltip("Double-click to rename").
		Children(func() {
			theme.Label(c, theme.Title, title, p.Text).SingleLine()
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
	def.Code = p.Text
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
	def.QuoteText = p.TextSecondary
	def.QuoteBarWidth = 2
	def.Alerts = [5]ui.Color{p.InfoInk, p.SuccessInk, p.AccentInk, p.WarningInk, p.DangerInk}
	def.Rule = p.Hairline
	def.TableBorder = p.Hairline
	def.Checkbox = p.Accent
	for i, style := range [6]theme.TextStyle{theme.Heading, theme.Title, theme.Prose, theme.Prose, theme.Prose, theme.Prose} {
		h := style.Spec()
		def.Headings[i] = markdown.HeadingStyle{Size: h.Size / prose.Size, Weight: 600, Color: p.Text, Top: 1.4, Bottom: 0.4}
	}
	def.Headings[3].Weight, def.Headings[4].Weight, def.Headings[5].Weight = 500, 500, 500
	def.Headings[5].Color = p.TextMuted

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

	title := "Setting up workspace…"
	if pl.Failed {
		title = "Setup failed"
	} else if strings.TrimSpace(pl.HostLabel) != "" {
		title = "Setting up " + strings.TrimSpace(pl.HostLabel) + "…"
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
		Padding(theme.Space12, theme.Space16).
		Gap(theme.Space12)
	if pl.Failed {
		card.Radius(theme.CardRadius).Background(p.DangerSoft)
	} else {
		theme.CardSurface(card, p)
	}

	card.Children(func() {
		// Header row: spinner or warning, title, elapsed time.
		ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(theme.Space8).Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Grow(1).MinWidth(0).Children(func() {
				if pl.Failed {
					theme.Icon(c, "exclamationmark.triangle", theme.IconRow, p.DangerInk).Shrink(0)
					theme.Label(c, theme.Title, title, p.DangerInk).SingleLine()
				} else {
					theme.Spinner(c, theme.IconControl, p.AccentInk)
					theme.Label(c, theme.Title, title, p.Text).SingleLine()
				}
			})
			if elapsedText != "" {
				theme.Tabular(theme.Label(c, theme.Small, elapsedText, p.TextMuted)).SingleLine().Shrink(0)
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
			ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(theme.Space6).Children(func() {
				for idx, chip := range chips {
					ui.Row(c.Key(fmt.Sprintf("setup-chip-%s-%d", threadID, idx))).Children(func() {
						theme.NeutralChip(c, chip)
					})
				}
			})
		}

		// Ordered setup steps.
		if len(pl.Steps) > 0 {
			ui.Column(c.Key("setup-steps-" + threadID)).FillWidth().Gap(theme.Space8).Children(func() {
				for _, step := range pl.Steps {
					s := step
					ui.Row(c.Key("setup-step-" + threadID + "-" + s.Key)).
						FillWidth().
						AlignItems(ui.Start).
						Gap(theme.Space8).
						Children(func() {
							ui.Row(c).Size(theme.IconRow+2, theme.IconRow+2).Center().Shrink(0).Children(func() {
								switch s.Status {
								case state.LaunchStepRunning:
									theme.Spinner(c, 12, p.AccentInk)
								case state.LaunchStepDone:
									theme.Icon(c, "checkmark.circle.fill", theme.IconControl, p.Success)
								case state.LaunchStepError:
									theme.Icon(c, "exclamationmark.triangle", theme.IconControl, p.DangerInk)
								default:
									ui.Box(c).Size(theme.Space8, theme.Space8).Radius(theme.Space4).Border(theme.HairlineWidth, p.TextFaint)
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
							ui.Column(c).Grow(1).Gap(theme.Space2).Children(func() {
								theme.Label(c, style, s.Label, lblColor)
								if detail := strings.TrimSpace(s.Detail); detail != "" {
									theme.Label(c, theme.Small, detail, p.TextMuted)
								}
							})

							if s.Status == state.LaunchStepDone && !s.StartedAt.IsZero() && !s.EndedAt.IsZero() {
								if ms := s.EndedAt.Sub(s.StartedAt).Milliseconds(); ms > 0 {
									theme.Tabular(theme.Label(c, theme.Small, formatDurationMs(ms), p.TextFaint)).SingleLine().Shrink(0)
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
			ui.Column(c).FillWidth().Gap(theme.Space2).Children(func() {
				theme.Label(c, theme.Body, errText, p.Text)
				theme.Label(c, theme.Small, state.ErrorRecoveryHint(errText), p.TextSecondary)
			})

			pendingID := pl.ID
			retryFn := pl.RetryFn
			ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(theme.Space4).Children(func() {
				if retryFn != nil {
					if theme.Button(c, "setup-retry-"+pendingID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "arrow.clockwise", Label: "Retry"}).Clicked() {
						retryFn()
					}
				}
				if theme.Button(c, "setup-dismiss-"+pendingID, theme.ButtonSpec{Variant: theme.ButtonDanger, Size: theme.SizeCompact, Icon: "xmark", Label: "Dismiss"}).Clicked() {
					st.DismissPendingLaunch(pendingID)
				}
			})
		}
	})
}

func renderCaptainBootstrapMessage(c *ui.Context, ts *chatViewState, msg protocol.Message) {
	p := theme.Current(c)
	key := msg.ID
	if key == "" {
		key = "bootstrap"
	}
	open := ts != nil && ts.ExpandedBootstrap[key]

	toggleText := "✦ Captain initialized · Show instructions ▸"
	if open {
		toggleText = "✦ Captain initialized · Hide instructions ▾"
	}

	ui.Column(c.Key("cap-boot-" + key)).
		FillWidth().
		Gap(theme.Space8).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.Center).Children(func() {
				pill := ui.ButtonBase(c.Key("cap-boot-toggle-"+key)).
					Height(theme.SizeCompact.Height()).
					Padding(0, theme.Space8).
					Radius(theme.ControlRadius).
					AlignItems(ui.Center).
					Cursor(ui.CursorPointer).
					Transition(theme.HoverFade).
					Label(toggleText).
					Expanded(open)
				fg := p.TextMuted
				if pill.Hovered() {
					pill.Background(p.Hover)
					fg = p.TextSecondary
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
					theme.Label(c, theme.Small, toggleText, fg).SingleLine()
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
					theme.CardSurface(ui.Column(c.Key("cap-boot-body-"+key)), p).
						FillWidth().
						Padding(theme.Space12).
						Children(func() {
							theme.Label(c, theme.Small, body, p.TextSecondary).LineHeight(1.5)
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

	// Right-aligned card bubble, its actions below. The time stays; the
	// actions show while the message is hovered or holds the focus.
	msgCol := ui.Column(c.Key("umsg-" + msg.ID))
	reveal := msgCol.Hovered() || msgCol.FocusWithin()
	msgCol.
		FillWidth().
		AlignItems(ui.End).
		Gap(theme.Space4).
		Children(func() {
			if isEditing {
				theme.CardSurface(
					ui.Column(c.Key("umsg-edit-card-"+msg.ID)).
						FillWidth().
						Padding(theme.Space12).
						Gap(theme.Space8),
					p,
				).Radius(theme.ModalRadius).Children(func() {
					theme.Prose.Apply(ui.TextArea(c.Key("umsg-editor-"+msg.ID), &ts.EditDraft).
						FillWidth().
						Lines(2, 6))
					ui.Row(c).FillWidth().Justify(ui.End).Gap(theme.Space6).Children(func() {
						if theme.Button(c, "umsg-edit-cancel-"+msg.ID, theme.ButtonSpec{Variant: theme.ButtonGhost, Label: "Cancel"}).Clicked() {
							ts.EditingMsgID = ""
							ts.EditDraft = ""
						}
						if theme.Button(c, "umsg-edit-save-"+msg.ID, theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: "Save & Branch"}).Clicked() {
							saveEditedMessage(st, threadID, msgIdx, strings.TrimSpace(ts.EditDraft))
							ts.EditingMsgID = ""
							ts.EditDraft = ""
						}
					})
				})
				return
			}

			// Card bubble capped at 77% width, its bottom-right corner tucked
			// toward the speaker's side.
			ui.Column(c.Key("umsg-bubble-"+msg.ID)).
				MaxWidthPercent(77).
				Padding(theme.Space8, theme.Space16).
				Gap(theme.Space6).
				Radius(theme.ModalRadius, theme.ModalRadius, theme.Space6, theme.ModalRadius).
				Background(p.Card).
				Border(theme.HairlineWidth, p.Border).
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
						ui.Row(c).Wrap().Gap(theme.Space6).Children(func() {
							for _, att := range msg.Attachments {
								if thumb := thumbs[att.ID]; thumb != nil {
									renderSentAttachmentThumb(c, st, threadID, "umsg-thumb-"+msg.ID+"-"+att.ID, att, thumb, tk)
								}
							}
						})
					}
					if len(chips) > 0 {
						ui.Row(c).Wrap().Gap(theme.Space6).Children(func() {
							for _, att := range chips {
								a := att
								chip := theme.ButtonFrame(c, "umsg-att-"+msg.ID+"-"+a.ID, theme.ButtonSecondary, theme.SizeCompact, false).
									Label(a.Filename)
								chip.OnClick(func() { openAttachmentPane(st, threadID, a) })
								chip.Children(func() {
									theme.Icon(c, "doc.text", 12, p.TextMuted)
									ui.Text(c, a.Filename).SingleLine()
								})
							}
						})
					}
				})

			if msg.SteerPending {
				renderPendingSteer(c, st, threadID, msg.ID)
			}

			// Right-aligned strip below the bubble: actions, versions, time.
			ui.Row(c.Key("umsg-actions-" + msg.ID)).
				AlignItems(ui.Center).
				Gap(theme.Space2).
				Children(func() {
					if strings.TrimSpace(msg.Text) != "" {
						copyLbl, ink := "Copy", ui.Color{}
						if ts.CopiedMsgID == msg.ID {
							copyLbl, ink = "Copied", p.SuccessInk
						}
						hoverReveal(ghostAction(c, "umsg-copy-"+msg.ID, "Copy your message", copyLbl, "", ink, func() {
							c.Services().WriteClipboard(msg.Text)
							ts.CopiedMsgID = msg.ID
							st.PushToast(state.ToastSuccess, "Copied", "Message copied to clipboard.")
						}), reveal)
					}

					if !state.IsPendingLaunchID(threadID) {
						hoverReveal(ghostAction(c, "umsg-edit-"+msg.ID, "Edit", "Edit", "", ui.Color{}, func() {
							ts.EditingMsgID = msg.ID
							ts.EditDraft = msg.Text
						}), reveal)
						hoverReveal(ghostAction(c, "umsg-retry-"+msg.ID, "Retry", "Retry", "", ui.Color{}, func() {
							retryMessage(st, threadID, msg.ID)
						}), reveal)
						hoverReveal(ghostAction(c, "umsg-fork-"+msg.ID, "Fork from "+msg.ID, "Fork here", "", ui.Color{}, func() {
							forkThread(st, threadID, msg.ID)
						}), reveal).Tooltip("Fork thread from this message")
					}

					// Branch version switcher < 1/2 >
					if totalVersions > 1 {
						versionStep := func(key, label, icon string, enabled bool, to int) {
							b := theme.Button(c, key+msg.ID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: icon, Tooltip: label, Disabled: !enabled})
							if b.Clicked() {
								switchMessageVersion(st, threadID, msgIdx, to)
							}
						}
						versionStep("ver-prev-", "Previous version", "chevron.left", activeVer > 1, activeVer-1)
						theme.Tabular(theme.Label(c, theme.Small, fmt.Sprintf("%d/%d", activeVer, totalVersions), p.TextMuted)).SingleLine()
						versionStep("ver-next-", "Next version", "chevron.right", activeVer < totalVersions, activeVer+1)
					}

					if !msg.CreatedAt.IsZero() {
						theme.Tabular(theme.Label(c, theme.Small, msg.CreatedAt.Format("15:04"), p.TextFaint)).
							Padding(0, theme.Space6).
							SingleLine()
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

	msgID := msg.ID
	runBackend(st, func(ctx context.Context) error {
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
	st.SetThreadStatus(threadID, protocol.ThreadStatusWorking)
	st.PushToast(state.ToastInfo, "Retrying turn", "Regenerating assistant response.")
	runBackend(st, func(ctx context.Context) error {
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

	ui.Column(c.Key("chat-err-banner-" + threadID)).
		FillWidth().
		Padding(theme.Space12).
		Gap(theme.Space6).
		Radius(theme.CardRadius).
		Background(p.DangerSoft).
		Shrink(0).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(theme.Space8).Children(func() {
				theme.Icon(c, "exclamationmark.triangle", theme.IconControl, p.DangerInk).Shrink(0)
				theme.Label(c, theme.BodyStrong, title, p.DangerInk).SingleLine()
			})
			ui.Column(c).FillWidth().Gap(theme.Space2).Padding(0, 0, 0, theme.IconControl+theme.Space8).Children(func() {
				theme.Label(c, theme.Body, detail, p.Text)
				theme.Label(c, theme.Small, hint, p.TextSecondary)
			})

			ui.Row(c).FillWidth().Wrap().AlignItems(ui.Center).Gap(theme.Space4).Padding(theme.Space2, 0, 0, theme.IconControl).Children(func() {
				if theme.Button(c, "chat-err-retry-"+threadID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "arrow.clockwise", Label: "Retry"}).Clicked() {
					retryFailedThread(st, cs, th, threadID)
				}
				if needsModels {
					if theme.Button(c, "chat-err-models-"+threadID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "gearshape", Label: "Models & Providers"}).Clicked() {
						st.Navigate(state.Route{Kind: state.RouteSettings, Section: "models"})
					}
				}
				if theme.Button(c, "chat-err-delete-"+threadID, theme.ButtonSpec{Variant: theme.ButtonDanger, Size: theme.SizeCompact, Icon: "trash", Label: deleteLabel}).Clicked() {
					deleteFailedThread(st, th, threadID)
				}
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
	streaming := msg.Status == "streaming"

	// Flat, unboxed markdown with a quiet footer. The model and token count
	// stay; the actions show while the message is hovered or holds the focus.
	row := ui.Column(c.Key("amsg-" + msg.ID))
	reveal := row.Hovered() || row.FocusWithin()
	// A row mounted fresh (thread opened, switched back to, or scrolled into
	// view) shows the text a streaming message already has at once; only text
	// arriving while the row stays mounted is revealed.
	live := ui.Local(row, liveRevealKey{}, func() bool { return false })
	row.
		FillWidth().
		Gap(theme.Space8).
		Children(func() {
			if strings.TrimSpace(msg.Reasoning) != "" {
				reasonKey := msg.ID
				if reasonKey == "" {
					reasonKey = "reasoning"
				}
				renderThinking(c, "amsg-reason-"+reasonKey, msg.Reasoning, ts.reasonOpenPtr(reasonKey))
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
				ui.Row(c.Key("amsg-chips-" + msg.ID)).FillWidth().Wrap().Gap(theme.Space6).Children(func() {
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
						chip := theme.ButtonFrame(c, fmt.Sprintf("amsg-chip-%s-%d", msg.ID, i), theme.ButtonSecondary, theme.SizeCompact, false).
							Label(lbl)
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
							theme.Icon(c, icon, 12, p.TextMuted)
							theme.Label(c, theme.Mono, lbl, p.TextSecondary).SingleLine()
						})
					}
				})
			}

			// Footer: live state, the model and tokens, then the actions,
			// which show while the message is hovered or holds the focus.
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(theme.Space2).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Padding(0, theme.Space6, 0, 0).Children(func() {
					if streaming {
						theme.ThinkingDots(c, 8, p.AccentInk)
					}
					if msg.Status == "aborted" {
						theme.TonalChip(c, theme.ToneWarning, "Stopped")
					}
					if msg.ModelID != "" {
						theme.Label(c, theme.Small, modelDisplayName(st, "", msg.ModelID), p.TextFaint).SingleLine()
					}
					if msg.Usage != nil && msg.Usage.TotalTokens > 0 {
						theme.Tabular(theme.Label(c, theme.Small, formatCompactTokens(msg.Usage.TotalTokens)+" tok", p.TextFaint)).SingleLine()
					}
				})

				if strings.TrimSpace(msg.Text) != "" {
					copyLbl, icon, ink := "Copy", "doc.on.doc", ui.Color{}
					if ts.CopiedMsgID == msg.ID {
						copyLbl, icon, ink = "Copied", "checkmark", p.SuccessInk
					}
					hoverReveal(ghostAction(c, "amsg-copy-"+msg.ID, "Copy message", copyLbl, icon, ink, func() {
						services.WriteClipboard(msg.Text)
						ts.CopiedMsgID = msg.ID
						st.PushToast(state.ToastSuccess, "Copied", "Message copied to clipboard.")
					}), reveal)
					hoverReveal(ghostAction(c, "amsg-quote-"+msg.ID, "Add message to chat", "Add to chat", "text.quote", ui.Color{}, func() {
						st.AddToChat(threadID, msg.Text)
					}), reveal)
				}
			})
		})
}

// renderThinking is the reasoning disclosure: one quiet row that opens to the
// text beside a hairline.
func renderThinking(c *ui.Context, key, text string, open *bool) {
	p := theme.Current(c)
	ui.Column(c.Key(key)).FillWidth().Gap(theme.Space6).Children(func() {
		hdr := ui.ButtonBase(c.Key(key+"-toggle")).
			AlignSelf(ui.Start).
			Height(theme.SizeCompact.Height()).
			Padding(0, theme.Space6, 0, 0).
			Gap(theme.Space4).
			AlignItems(ui.Center).
			Radius(theme.ControlRadius).
			Cursor(ui.CursorPointer).
			Label("Thinking").
			Expanded(*open)
		fg := p.TextMuted
		if hdr.Hovered() {
			fg = p.TextSecondary
		}
		hdr.OnClick(func() { *open = !*open })
		hdr.Children(func() {
			chev := "chevron.right"
			if *open {
				chev = "chevron.down"
			}
			theme.Icon(c, chev, 10, fg)
			theme.Label(c, theme.Small, "Thinking", fg).SingleLine()
		})
		if *open {
			ui.Column(c).
				FillWidth().
				Padding(theme.Space2, 0, theme.Space2, theme.Space12).
				BorderStartWidth(theme.HairlineWidth).
				BorderColor(p.Border).
				Children(func() {
					theme.Label(c, theme.Body, text, p.TextSecondary).LineHeight(1.5)
				})
		}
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
		Gap(theme.Space8).
		Children(func() {
			// A quiet centered summary that discloses the actions.
			ui.Row(c.Key(clusterKey + "-line")).
				FillWidth().
				Justify(ui.Center).
				Children(func() {
					hdr := ui.ButtonBase(c.Key(clusterKey+"-hdr")).
						Height(theme.SizeCompact.Height()).
						Padding(0, theme.Space8).
						Radius(theme.ControlRadius).
						AlignItems(ui.Center).
						Gap(theme.Space6).
						Cursor(ui.CursorPointer).
						Transition(theme.HoverFade).
						Label(summary).
						Expanded(expanded)
					fg := p.TextMuted
					if hdr.Hovered() {
						hdr.Background(p.Hover)
						fg = p.TextSecondary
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
							theme.Spinner(c, 12, p.AccentInk)
						case failedCount > 0:
							theme.Icon(c, "exclamationmark.triangle", 12, p.DangerInk)
						default:
							theme.Icon(c, "checkmark", 12, fg)
						}
						theme.Tabular(theme.Label(c, theme.Small, summary, fg)).SingleLine()
						chev := "chevron.right"
						if expanded {
							chev = "chevron.down"
						}
						theme.Icon(c, chev, 10, p.TextFaint)
					})
				})

			if expanded {
				ui.Column(c.Key(clusterKey + "-items")).
					FillWidth().
					Children(func() {
						// The rail runs from the first node to the last; each node
						// covers it with the panel color.
						if len(items) > 1 {
							half := theme.SizeDefault.Height() / 2
							ui.Box(c).
								Absolute().
								Left((toolRailWidth - theme.HairlineWidth) / 2).
								Top(half).
								Bottom(half).
								Width(theme.HairlineWidth).
								Background(p.Border)
						}
						for i, item := range items {
							renderToolRow(c, st, ts, threadID, item, i == len(items)-1)
						}
					})
			}
		})
}

// toolRailWidth is the gutter of an expanded tool cluster: a node per action
// on a vertical hairline.
const toolRailWidth float32 = 20

func renderToolRow(c *ui.Context, st *state.AppState, ts *chatViewState, threadID string, item protocol.TurnItem, last bool) {
	p := theme.Current(c)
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
	lineH := theme.SizeDefault.Height()
	// A touched path that is also the argument opens from the argument
	// itself rather than from a second chip below it.
	argPath := slices.Index(item.TouchedPaths, item.InputSummary)
	openPath := func(path string) {
		st.OpenPaneTab(threadID, "", state.PaneTab{
			Kind:     state.PaneFile,
			Title:    filepath.Base(path),
			Path:     path,
			Closable: true,
		})
	}

	ui.Row(c.Key("trow-" + item.ID)).
		FillWidth().
		AlignItems(ui.Stretch).
		Gap(theme.Space8).
		Children(func() {
			// The action's node on the rail.
			ui.Column(c).Width(toolRailWidth).AlignItems(ui.Center).Shrink(0).Children(func() {
				ui.Row(c).Size(theme.IconRow, theme.IconRow).Margin((lineH-theme.IconRow)/2, 0).Center().Radius(theme.PillRadius).Background(p.Canvas).Children(func() {
					if item.Phase == protocol.TurnPhaseForming || item.Phase == protocol.TurnPhaseRunning {
						theme.Spinner(c, 12, p.AccentInk)
					} else {
						icon, col := toolKindMeta(item.Kind, item.Phase, p)
						theme.Icon(c, icon, theme.IconControl, col)
					}
				})
			})

			body := ui.Column(c).Grow(1).MinWidth(0).Gap(theme.Space4)
			if !last {
				body.Padding(0, 0, theme.Space2, 0)
			}
			body.Children(func() {
				ui.Row(c).FillWidth().MinHeight(lineH).AlignItems(ui.Center).Gap(theme.Space8).Children(func() {
					ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Grow(1).MinWidth(0).Children(func() {
						theme.Label(c, theme.BodyStrong, title, p.Text).SingleLine().Shrink(0)
						switch {
						case argPath >= 0:
							path := item.InputSummary
							arg := ui.ButtonBase(c.Key(fmt.Sprintf("trow-fp-%s-%d", item.ID, argPath))).
								Shrink(1).
								MinWidth(0).
								Padding(theme.Space2, theme.Space4).
								Radius(theme.KbdRadius).
								Cursor(ui.CursorPointer).
								Transition(theme.HoverFade).
								Label("Open " + path)
							fg := p.TextMuted
							if arg.Hovered() {
								arg.Background(p.Hover)
								fg = p.TextSecondary
							}
							arg.OnClick(func() { openPath(path) })
							arg.Children(func() {
								theme.Label(c, theme.Mono, path, fg).SingleLine()
							})
						case item.InputSummary != "" && item.InputSummary != title:
							theme.Label(c, theme.Mono, item.InputSummary, p.TextMuted).SingleLine().Shrink(1).MinWidth(0)
						}
					})
					ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Shrink(0).Children(func() {
						if item.ExitCode != nil && *item.ExitCode != 0 {
							theme.TonalChip(c, theme.ToneDanger, "exit "+strconv.Itoa(*item.ExitCode))
						} else if item.ExitCode == nil && item.Phase == protocol.TurnPhaseFailed {
							theme.TonalChip(c, theme.ToneDanger, string(item.Phase))
						}
						if item.DurationMs > 0 {
							theme.Tabular(theme.Label(c, theme.Small, formatDurationMs(item.DurationMs), p.TextMuted)).
								TextAlign(ui.End).
								MinWidth(44).
								SingleLine()
						}
						if hasOutput {
							lbl, chev := "Output", "chevron.right"
							if showOut {
								lbl, chev = "Hide", "chevron.down"
							}
							ghostAction(c, "trow-out-btn-"+item.ID, lbl+" "+title, lbl, chev, ui.Color{}, func() {
								if ts != nil {
									if ts.ExpandedToolOut == nil {
										ts.ExpandedToolOut = make(map[string]bool)
									}
									ts.ExpandedToolOut[item.ID] = !showOut
								}
							})
						}
					})
				})

				// Touched files, each opening in a file pane.
				if len(item.TouchedPaths) > 0 && (argPath < 0 || len(item.TouchedPaths) > 1) {
					ui.Row(c).FillWidth().Wrap().Gap(theme.Space4).Children(func() {
						for i, tp := range item.TouchedPaths {
							if i == argPath {
								continue
							}
							path := tp
							chip := theme.ButtonFrame(c, fmt.Sprintf("trow-fp-%s-%d", item.ID, i), theme.ButtonGhost, theme.SizeCompact, false).
								Background(p.Hover).
								Label("Open " + path)
							chip.OnClick(func() { openPath(path) })
							chip.Children(func() {
								theme.Icon(c, "doc.text", 12, p.TextMuted)
								theme.Label(c, theme.Mono, path, p.TextSecondary).SingleLine()
							})
						}
					})
				}

				// Expandable live command output tail on the code surface.
				if showOut {
					ui.Column(c.Key("trow-out-box-"+item.ID)).
						FillWidth().
						Padding(theme.Space8, theme.Space12).
						Gap(theme.Space6).
						Radius(theme.CardRadius).
						Background(p.CodeBg).
						Children(func() {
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
							theme.Label(c, theme.Mono, displayOut, outCol)

							if item.Error != "" && liveOut != "" {
								theme.Label(c, theme.Mono, "Error: "+item.Error, p.DangerInk)
							}

							if !ts.LoadedFullOut[item.ID] {
								loadLbl := "Load full output"
								if ts.LoadingFullOut[item.ID] {
									loadLbl = "Loading..."
								}
								ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
									b := theme.Button(c, "trow-loadfull-"+item.ID, theme.ButtonSpec{
										Variant:  theme.ButtonGhost,
										Size:     theme.SizeCompact,
										Label:    loadLbl,
										Loading:  ts.LoadingFullOut[item.ID],
										Disabled: ts.LoadingFullOut[item.ID],
									})
									if b.Clicked() {
										loadFullToolOutput(st, ts, threadID, item.ID)
									}
								})
							}
						})
				}
			})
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
	c *ui.Context,
	st *state.AppState,
	ts *chatViewState,
	key string,
	item protocol.TurnItem,
) {
	p := theme.Current(c)
	data := state.ParseNotificationTurnItem(item)

	expandKey := item.ID
	if expandKey == "" {
		expandKey = key
	}
	expanded := ts != nil && ts.ExpandedToolOut[expandKey]

	tone := theme.ToneSuccess
	switch data.StatusKind {
	case "failed":
		tone = theme.ToneDanger
	case "needs_you":
		tone = theme.ToneWarning
	case "working":
		tone = theme.ToneInfo
	}
	tc := p.Tone(tone)

	theme.CardSurface(ui.Column(c.Key(key)), p).
		FillWidth().
		Padding(theme.Space12).
		Gap(theme.Space6).
		Children(func() {
			hdr := ui.ButtonBase(c.Key(key + "-toggle")).
				FillWidth().
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(theme.Space8).
				Cursor(ui.CursorPointer).
				Label(data.Title).
				Expanded(expanded)
			hdr.OnClick(func() {
				if ts != nil {
					if ts.ExpandedToolOut == nil {
						ts.ExpandedToolOut = make(map[string]bool)
					}
					ts.ExpandedToolOut[expandKey] = !expanded
				}
			})
			hdr.Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Grow(1).MinWidth(0).Children(func() {
					ui.Row(c).
						Size(theme.SizeCompact.Height(), theme.SizeCompact.Height()).
						Center().
						Radius(theme.ControlRadius).
						Background(tc.Soft).
						Shrink(0).
						Children(func() {
							ui.Icon(c, notifBellSVG).Size(theme.IconControl, theme.IconControl).TextColor(tc.Ink)
						})
					theme.Label(c, theme.BodyStrong, data.Title, p.Text).SingleLine().Grow(1)
				})
				ui.Row(c).AlignItems(ui.Center).Gap(theme.Space6).Shrink(0).Children(func() {
					theme.TonalChip(c, tone, data.StatusLabel)
					chev := "chevron.right"
					if expanded {
						chev = "chevron.down"
					}
					theme.Icon(c, chev, 10, p.TextFaint)
				})
			})

			if !expanded {
				if data.Preview != "" {
					var previews *state.PlainPreviewCache
					if ts != nil {
						previews = &ts.NotifPreviews
					}
					theme.Label(c, theme.Small, previews.Text(expandKey, data.Preview), p.TextSecondary).
						Padding(0, 0, 0, theme.SizeCompact.Height()+theme.Space8).
						SingleLine()
				}
			} else {
				var mdOpts *markdown.Options
				if ts != nil {
					mdOpts = ts.MarkdownOpts
				}
				ui.Column(c.Key(key+"-body")).
					FillWidth().
					Padding(theme.Space4, 0, 0, theme.SizeCompact.Height()+theme.Space8).
					Gap(theme.Space8).
					Children(func() {
						markdown.View(c.Key(key+"-md"), data.FullBody, mdOpts).FillWidth()

						if data.Branch != "" || data.FromThreadID != "" {
							ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Wrap().Gap(theme.Space8).Children(func() {
								if data.Branch != "" {
									theme.Label(c, theme.Mono, "Branch: "+data.Branch, p.TextMuted).SingleLine()
								}
								if data.FromThreadID != "" {
									targetID := data.FromThreadID
									if theme.Button(c, key+"-open-crew", theme.ButtonSpec{
										Variant: theme.ButtonSecondary,
										Size:    theme.SizeCompact,
										Icon:    "bubble.left.and.bubble.right",
										Label:   "Open crew thread",
									}).Clicked() {
										st.OpenOrFocusThread(targetID)
									}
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
	liveOut := ""
	if st != nil {
		liveOut = st.CommandOutputs[item.ID]
	}
	vis, _ := state.ParseHTMLVisualTurnItem(item, liveOut)
	hasURL := strings.TrimSpace(vis.FileURL) != ""

	card := theme.CardSurface(ui.Row(c.Key(key)), p).
		FillWidth().
		Padding(theme.Space12).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(theme.Space12)

	card.Children(func() {
		ui.Row(c).AlignItems(ui.Center).Gap(theme.Space12).Grow(1).MinWidth(0).Children(func() {
			ui.Row(c).
				Size(theme.SizeLarge.Height(), theme.SizeLarge.Height()).
				Center().
				Radius(theme.RowRadius).
				Background(p.AccentSoft).
				Shrink(0).
				Children(func() {
					theme.Icon(c, "sparkles", theme.IconRow, p.AccentInk)
				})

			ui.Column(c).Grow(1).MinWidth(0).Gap(theme.Space2).Children(func() {
				ui.Row(c).FillWidth().AlignItems(ui.Center).Wrap().Gap(theme.Space6).Children(func() {
					theme.Label(c, theme.BodyStrong, vis.Title, p.Text).SingleLine()
					theme.TonalChip(c, theme.ToneAccent, "Interactive Visual")
				})
				if vis.Description != "" {
					theme.Label(c, theme.Small, vis.Description, p.TextSecondary)
				}
			})
		})

		b := theme.Button(c, key+"-open-visual", theme.ButtonSpec{
			Variant:  theme.ButtonPrimary,
			Icon:     "sparkles",
			Label:    "Open Visual",
			Disabled: !hasURL,
		})
		if !hasURL {
			b.Opacity(0.45)
		}
		if b.Clicked() && hasURL {
			st.OpenVisualArtifact(threadID, vis.FileURL, vis.Title)
		}
	})
}

// renderDiffCard renders an inline DiffCard that jumps to the Diffs pane when clicked.
func renderDiffCard(c *ui.Context, st *state.AppState, threadID, key string, paths []string) {
	p := theme.Current(c)
	primary := ""
	if len(paths) > 0 {
		primary = paths[0]
	}
	title := primary

	card := theme.CardButton(c, key).
		FillWidth().
		Padding(theme.Space6, theme.Space6, theme.Space6, theme.Space12).
		Gap(theme.Space4).
		Label("Open diff for " + title)
	viewFg := p.TextSecondary
	if card.Hovered() {
		viewFg = p.Text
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
		ui.Column(c).FillWidth().Gap(theme.Space2).Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(theme.Space8).Children(func() {
				theme.Icon(c, "doc.on.doc", theme.IconControl, p.TextMuted).Shrink(0)
				theme.Label(c, theme.Mono, title, p.Text).SingleLine().Grow(1).MinWidth(0)
				ui.Row(c).
					Height(theme.SizeCompact.Height()).
					Padding(0, theme.Space8).
					Radius(theme.ControlRadius).
					AlignItems(ui.Center).
					Gap(theme.Space4).
					Shrink(0).
					Background(hoverFill(card.Hovered(), p)).
					Children(func() {
						theme.Label(c, theme.SmallStrong, "View diff", viewFg).SingleLine()
						theme.Icon(c, "chevron.right", 10, viewFg)
					})
			})
			if len(paths) > 1 {
				ui.Column(c).FillWidth().Gap(theme.Space2).Padding(0, 0, theme.Space6, theme.IconControl+theme.Space8).Children(func() {
					for _, path := range paths[1:] {
						theme.Label(c, theme.Mono, path, p.TextMuted).SingleLine()
					}
				})
			}
		})
	})
}

// hoverFill is the ghost-control fill of a part that lights with its parent.
func hoverFill(hovered bool, p theme.Palette) ui.Color {
	if hovered {
		return p.Hover
	}
	return ui.Transparent
}

func renderWaitingMarker(c *ui.Context, st *state.AppState, key, title, detail string, onCancel func()) {
	p := threadPalette(c, st)
	if strings.TrimSpace(title) == "" {
		title = "Thinking…"
	}
	ui.Row(c.Key(key)).
		FillWidth().
		Padding(theme.Space4, 0).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(theme.Space8).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Grow(1).MinWidth(0).Children(func() {
				dot := theme.Dot(c.Key(key+"-dot"), p.Accent)
				if !c.Preferences().ReduceMotion {
					pulse := dot.Loop("thinking-dot", 1400*time.Millisecond, ui.Bounce(theme.EaseInOut))
					dot.Opacity(0.45 + 0.55*pulse)
				}
				theme.ShimmerText(c, title, theme.Small.Spec().Size, p.TextMuted, p.Text)
				if detail != "" {
					theme.Label(c, theme.Small, detail, p.TextFaint).SingleLine().Shrink(0)
				}
			})
			if onCancel != nil {
				ghostAction(c, key+"-cancel", "Cancel active run", "Cancel", "", ui.Color{}, onCancel)
			}
		})
}

func renderSummaryCard(c *ui.Context, ts *chatViewState, key, title, detail string) {
	p := theme.Current(c)
	open := ts != nil && ts.ExpandedSummary[key]

	// A quiet centered divider that discloses the summary.
	ui.Column(c.Key(key)).
		FillWidth().
		Gap(theme.Space8).
		Children(func() {
			ui.Row(c).FillWidth().AlignItems(ui.Center).Gap(theme.Space12).Children(func() {
				ui.Box(c).Grow(1).Height(theme.HairlineWidth).Background(p.Hairline)
				row := ui.ButtonBase(c.Key(key+"-toggle")).
					Height(theme.SizeCompact.Height()).
					Padding(0, theme.Space8).
					Radius(theme.ControlRadius).
					AlignItems(ui.Center).
					Gap(theme.Space6).
					Shrink(0).
					Cursor(ui.CursorPointer).
					Transition(theme.HoverFade).
					Label(title).
					Expanded(open)
				fg := p.TextMuted
				if row.Hovered() {
					row.Background(p.Hover)
					fg = p.TextSecondary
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
					theme.Icon(c, "arrow.down.right.and.arrow.up.left", 11, fg)
					theme.Label(c, theme.Small, title, fg).SingleLine()
					chev := "chevron.right"
					if open {
						chev = "chevron.down"
					}
					theme.Icon(c, chev, 10, p.TextFaint)
				})
				ui.Box(c).Grow(1).Height(theme.HairlineWidth).Background(p.Hairline)
			})
			if open && detail != "" {
				ui.Column(c).
					FillWidth().
					Padding(theme.Space2, 0, theme.Space2, theme.Space12).
					BorderStartWidth(theme.HairlineWidth).
					BorderColor(p.Border).
					Children(func() {
						theme.Label(c, theme.Body, detail, p.TextSecondary)
					})
			}
		})
}

func renderErrorRow(c *ui.Context, st *state.AppState, threadID, key, msgID, detail string) {
	p := theme.Current(c)
	detail = strings.TrimSpace(detail)
	if detail == "" {
		detail = "An unexpected error occurred during this run."
	}
	ui.Row(c.Key(key)).
		FillWidth().
		Padding(theme.Space8, theme.Space8, theme.Space8, theme.Space12).
		Radius(theme.CardRadius).
		Background(p.DangerSoft).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(theme.Space12).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(theme.Space8).Grow(1).MinWidth(0).Children(func() {
				theme.Icon(c, "exclamationmark.triangle", theme.IconControl, p.DangerInk).Shrink(0)
				theme.Label(c, theme.Body, detail, p.DangerInk).Grow(1).Basis(0)
			})
			if msgID != "" {
				if theme.Button(c, key+"-retry", theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: "Retry"}).Clicked() {
					retryMessage(st, threadID, msgID)
				}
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

	prevStatus := protocol.ThreadStatusIdle
	if th, ok := st.FindThread(threadID); ok && th != nil {
		prevStatus = th.Status
	}

	delivery := "auto"
	steer := isRunning && busyDeliveryFor(st, cs, threadID) == "steer"
	var optimisticID string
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
			optimisticID = msg.ID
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
	}, func(err error) {
		if err == nil || errors.Is(err, state.ErrBackendUnavailable) {
			return
		}
		if !steer {
			if cur, ok := st.FindThread(threadID); ok && cur.Status == protocol.ThreadStatusWorking && cur.ActiveRunID == "" {
				st.SetThreadStatus(threadID, prevStatus)
			}
			if optimisticID != "" {
				msgs := st.ActiveMessages[threadID]
				for i := len(msgs) - 1; i >= 0; i-- {
					if msgs[i].ID == optimisticID {
						st.ActiveMessages[threadID] = slices.Delete(msgs, i, i+1)
						break
					}
				}
			}
			if st.ThreadErrors == nil {
				st.ThreadErrors = make(map[string]string)
			}
			st.ThreadErrors[threadID] = err.Error()
		}
		st.PushToast(state.ToastError, "Failed to send message", err.Error())
	})
}

// pendingSteerNote is shown under a steered message the agent has not taken
// yet: providers such as Claude hold a steer until the current tool call ends.
const pendingSteerNote = "Waiting for the agent's current step to finish"

// renderPendingSteer marks a steered message the provider has not taken yet
// and offers to interrupt the running turn to deliver it now.
func renderPendingSteer(c *ui.Context, st *state.AppState, threadID, msgID string) {
	p := theme.Current(c)
	ui.Row(c.Key("umsg-steer-pending-" + msgID)).
		AlignItems(ui.Center).
		Gap(theme.Space6).
		Children(func() {
			theme.Icon(c, "clock", 12, p.TextMuted)
			theme.Label(c, theme.Small, pendingSteerNote, p.TextMuted).SingleLine()
			if theme.Button(c, "umsg-steer-interrupt-"+msgID, theme.ButtonSpec{
				Variant: theme.ButtonDangerCharged,
				Size:    theme.SizeCompact,
				Icon:    "bolt",
				Label:   "Interrupt now",
			}).Clicked() {
				interruptPendingSteer(st, threadID, msgID)
			}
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
