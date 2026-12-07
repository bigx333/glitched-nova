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
	mygostyle "github.com/egoist/mygo/style"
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

// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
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
	// TODO(mygo 1.0): ui.ListState is gone: List takes items, a key and a row function; selection is a *ui.Signal[K] or a *ui.Set[K]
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
	p := threadPalette(st)
	// TODO(mygo 1.0): c.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
	services := c.Services()

	canvasBg := p.Canvas
	if st.HasCanvasBackground() {
		canvasBg = mygostyle.Color{}
	}

	// TODO(mygo 1.0): .Background(canvasBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	root := ui.Column().Key("chat-view-"+threadID).
		Style(mygostyle.Grow(1), mygostyle.Width(mygostyle.Fill), mygostyle.Height(mygostyle.Fill), mygostyle.Background(canvasBg), mygostyle.Overflow(mygostyle.Clip))

	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
	ts := ui.Local(root, chatViewStateKey{}, newChatViewState)
	cs := ui.Local(root, composerStateKey{}, func() composerState {
		return composerState{}
	})
	resolveComposerDefaults(cs, st, threadID)
	if applyChatQuotes(st, cs, threadID) {
		cs.InputHandle.Focus()
	}

	// Maintain theme-synced markdown.Options for streaming & settled messages.
	if ts.MarkdownOpts == nil || ts.MarkdownDark != p.Dark {
		ts.MarkdownDark = p.Dark
		ts.MarkdownOpts = buildMarkdownOptions(st, threadID, p, services)
		// User bubbles sit on the card, so their prose reads at Text rank.
		ts.UserMarkdownOpts = buildMarkdownOptions(st, threadID, p, services)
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
		renderThreadActionHeader(st, cs, th, threadID, forkCurrentThread, func() {
			rollbackCurrentThread("")
		})

		// 1. Timeline area (virtualized List + scroll-edge fade + right-edge message TOC rail + floating Jump to latest pill)
		timelineWrap := ui.Row().Key("chat-tl-wrap-"+threadID).
			Style(mygostyle.Grow(1), mygostyle.Width(mygostyle.Fill), mygostyle.Overflow(mygostyle.Clip))

		timelineWrap.Children(func() {
			listBox := ui.Column().Key("chat-tl-col-"+threadID).
				Style(mygostyle.Grow(1), mygostyle.Height(mygostyle.Fill), mygostyle.Overflow(mygostyle.Clip))

			listBox.Children(func() {
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if len(entries) == 0 {
					title := "Start the conversation"
					if th != nil && th.Title != "" {
						title = th.Title
					}
					theme.EmptyState("bubble.left.and.bubble.right", title, "Send a prompt below or type / for commands and @ to reference files.", nil)
				} else {
					// TODO(mygo 1.0): ui.List takes the items and a key in 1.0, not a *ListState: ui.List(items, func(it T) K { … }, func(it T, r ui.ListRow) { … }); what ListState held are the list's methods (.Select, .SelectMany, .FollowEnd, .RowHeight…)
					// TODO(mygo 1.0): .Rows is not in 1.0: see docs/ui/migration.md
					// TODO(mygo 1.0): ItemKey is gone: a collection's key is its second argument (ui.List(items, key, row))
					ui.List(&ts.ListState, len(entries)).Key("chat-list-"+threadID).
						ItemKey(func(i int) any {
							return entries[i].Key
						}).
						Style(mygostyle.Grow(1), mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space16, theme.Space24, 48, theme.Space24), mygostyle.Gap(theme.Space16)).
						Rows(func(row ui.ListRow) {
							entry := entries[row.Index]
							ui.Column(row.Context).
								Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center)).
								Children(func() {
									ui.Column(row.Context).
										Style(mygostyle.Width(mygostyle.Fill), mygostyle.MaxWidth(theme.ReadingWidth)).
										Children(func() {
											renderTimelineRow(row.Context, st, ts, threadID, entry, stopActiveRun, services)
										})
								})
						})

					// Smooth Glitched scroll-edge fade directly above the floating composer
					// (omitted when a canvas background effect is active so it shines through).
					if !st.HasCanvasBackground() {
						ui.Box().Key("chat-scroll-edge-"+threadID).
							Style(mygostyle.Position(mygostyle.Absolute), mygostyle.Bottom(0), mygostyle.Left(0), mygostyle.Right(0), mygostyle.Height(48)).
							PassThrough(true).
							Material(glass.ScrollEdge{Bottom: true, Background: p.Canvas})
					}

					// Floating frosted Jump to latest pill when scrolled up from the end.
					if !ts.ListState.AtEnd() {
						pillWrap := ui.Row().Key("scroll-end-wrap-"+threadID).
							Style(mygostyle.Position(mygostyle.Absolute), mygostyle.Bottom(14), mygostyle.Left(0), mygostyle.Right(0), mygostyle.Justify(mygostyle.Center)).
							PassThrough(true)
						pillWrap.Children(func() {
							// TODO(mygo 1.0): .Height(theme.SizeDefault.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							pill := ui.ButtonBase().Key("scroll-end-pill-"+threadID).
								Style(mygostyle.Height(theme.SizeDefault.Height()), mygostyle.Padding(0, theme.Space12), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space6), mygostyle.Cursor(mygostyle.CursorPointer)).
								Label("Scroll to latest")
							theme.PopoverSurface(pill, p).Radius(theme.PillRadius)
							// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
							if pill.Hovered() {
								// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
								pill.Background(theme.Over(p.Hover, p.Popover))
							}
							// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
							pill.Transition(theme.Enter(theme.EnterPop))
							pill.OnClick(func() {
								ts.ListState.FollowEnd = true
								ts.ListState.ScrollToEnd()
							})
							pill.Children(func() {
								theme.Icon("arrow.down", 12, p.TextSecondary)
								theme.Label(theme.SmallStrong, "Jump to latest", p.Text).SingleLine()
							})
						})
					}
				}
			})

			// Right-edge message table of contents rail
			renderChatTOC(st, ts, threadID, entries, timelineWrap.Bounds().W)
		})

		// 2. Bottom dock in the reading column: takeovers, message queue, composer, env row.
		// TODO(mygo 1.0): .Background(canvasBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		dock := ui.Column().Key("chat-dock-"+threadID).
			Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Padding(theme.Space4, theme.Space24, theme.Space12, theme.Space24), mygostyle.Background(canvasBg), mygostyle.NoShrink(true))

		dock.Children(func() {
			ui.Column().Key("chat-dock-inner-"+threadID).
				Style(mygostyle.Width(mygostyle.Fill), mygostyle.MaxWidth(theme.ReadingWidth), mygostyle.Gap(theme.Space8)).
				Children(func() {
					if th != nil && th.Status == protocol.ThreadStatusError && pl == nil {
						renderThreadErrorBanner(st, cs, th, threadID)
					}
					if pl == nil {
						renderRateLimitBanner(st, threadID)
					}
					renderTakeoverStack(st, threadID)
					renderMessageQueue(st, threadID)
					composerDisabled := pl != nil
					composerPlaceholder := ""
					if pl != nil {
						if pl.Failed {
							composerPlaceholder = "Setup failed — retry or dismiss above"
						} else {
							composerPlaceholder = "Setting up environment…"
						}
					}
					renderComposer(st, cs, composerOptions{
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
					renderComposerFooter(st, cs, threadID)
				})
		})
	})

	return root
}

func renderThreadActionHeader(

	st *state.AppState,
	cs *composerState,
	th *protocol.Thread,
	threadID string,
	onFork func(),
	onRollback func(),
) {
	p := theme.Current()
	tk := novaStyle(p)
	title := "Thread"
	if th != nil && strings.TrimSpace(th.Title) != "" {
		title = th.Title
	}
	inPlanMode := cs != nil && cs.PermissionMode == protocol.PermissionPlan
	if !inPlanMode && th != nil && th.PermissionMode == protocol.PermissionPlan {
		inPlanMode = true
	}

	ui.Row().Key("chat-hdr-"+threadID).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Height(theme.HeaderHeight), mygostyle.Padding(0, theme.Space8, 0, theme.Space16), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.SpaceBetween), mygostyle.Gap(theme.Space8), mygostyle.NoShrink(true)).
		Children(func() {
			ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8), mygostyle.Grow(1), mygostyle.MinWidth(0)).Children(func() {
				renderThreadHeaderTitle(st, th, threadID, title)
				if inPlanMode {
					theme.TonalChip(theme.ToneInfo, "Plan mode")
				}
			})
			if !state.IsPendingLaunchID(threadID) {
				ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space2), mygostyle.NoShrink(true)).Children(func() {
					ghostAction("chat-hdr-fork-"+threadID, "Fork thread", "Fork", "arrow.triangle.branch", mygostyle.Color{}, onFork).
						Tooltip("Fork thread into a new conversation (/fork)")
					ghostAction("chat-hdr-rollback-"+threadID, "Rollback", "Rollback", "arrow.uturn.backward", mygostyle.Color{}, onRollback).
						Tooltip("Rollback workspace to latest checkpoint (/rollback)")
				})
			}
		})
	hairlineDivider(tk)
}

// ghostAction builds a compact ghost button showing text beside an optional
// icon, named label for assistive technology and tests. A non-zero ink
// replaces the ghost text color, as for a "Copied" confirmation.
func ghostAction(key, label, text, icon string, ink mygostyle.Color, onClick func()) ui.Element {
	p := theme.Current()
	b := theme.ButtonFrame(key, theme.ButtonGhost, theme.SizeCompact, false).Label(label)
	fg := p.TextSecondary
	if b.Hovered() || b.Pressed() {
		fg = p.Text
	}
	if ink != (mygostyle.Color{}) {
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
			theme.Icon(icon, 12, fg)
		}
		ui.Text(text).Style(mygostyle.SingleLine(true))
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
	// TODO(mygo 1.0): style.Transform has no Fade: fade with s.Opacity(1 - fade) (Fade fade was left out)
	return el.AnimatePose(mygostyle.Transform{}, ui.Animation{Duration: theme.MotionFast, Ease: theme.EaseOut})
}

// renderThreadHeaderTitle renders the header title. A Captain's title is
// renamed in place by double-click or its context menu's Rename….
func renderThreadHeaderTitle(st *state.AppState, th *protocol.Thread, threadID, title string) {
	c := ui.Current()
	p := theme.Current()
	if th == nil || th.Kind != protocol.ThreadKindCaptain || state.IsPendingLaunchID(threadID) {
		theme.Label(theme.Title, title, p.Text).SingleLine()
		return
	}
	if st.Rename.Editing(threadID, state.RenameSurfaceHeader) {
		// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
		theme.InlineEdit(c.Key("chat-hdr-rename-"+threadID), &st.Rename.Draft, theme.InlineEditOptions{
			Label:     "Captain name",
			MaxLength: state.MaxThreadTitleLen,
			OnCommit:  st.CommitThreadRename,
			OnCancel:  func() { st.CancelThreadRenameFor(threadID, state.RenameSurfaceHeader) },
		}).MaxWidth(420)
		return
	}
	rename := func() { st.BeginThreadRename(threadID, state.RenameSurfaceHeader) }
	el := ui.Row().Key("chat-hdr-title-"+threadID).
		Style(mygostyle.Align(mygostyle.Center), mygostyle.Shrink(1), mygostyle.MinWidth(0)).
		Tooltip("Double-click to rename").
		Children(func() {
			theme.Label(theme.Title, title, p.Text).SingleLine()
		})
	el.PopoverMenu(func(m *ui.Menu) {
		if m.Item("Rename…").Chosen() {
			rename()
		}
	})
	// TODO(mygo 1.0): DoubleClicked() is gone: use .OnPointer and the event's click count
	if el.DoubleClicked() {
		rename()
	}
}

// TODO(mygo 1.0): ui.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
func buildMarkdownOptions(

	st *state.AppState,
	threadID string,
	p theme.Palette,
	services ui.Services,
) *markdown.Options {
	// Chat prose: the Prose step of the type scale, headings on the scale
	// above it, quiet inline code, code one step below the panel, and
	// tables and quotes drawn with hairlines and tone bars.
	c := ui.Current()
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
	def.Alerts = [5]mygostyle.Color{p.InfoInk, p.SuccessInk, p.AccentInk, p.WarningInk, p.DangerInk}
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

// TODO(mygo 1.0): ui.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
func renderTimelineRow(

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
			renderUserMessage(st, ts, threadID, entry.MessageIdx, msgs[entry.MessageIdx])
		}
	case entryCaptainBootstrap:
		if entry.MessageIdx >= 0 && entry.MessageIdx < len(msgs) {
			renderCaptainBootstrapMessage(ts, msgs[entry.MessageIdx])
		}
	case entryAgentMessage:
		if entry.MessageIdx >= 0 && entry.MessageIdx < len(msgs) {
			renderAgentMessage(st, ts, threadID, msgs[entry.MessageIdx], services)
		}
	case entryActivityCluster:
		renderActivityCluster(st, ts, threadID, entry.Key, entry.Items)
	case entryNotificationCard:
		if len(entry.Items) > 0 {
			renderNotificationCard(st, ts, entry.Key, entry.Items[0])
		}
	case entryHTMLVisualCard:
		if len(entry.Items) > 0 {
			renderHTMLVisualCard(st, threadID, entry.Key, entry.Items[0])
		}
	case entryDiffCard:
		renderDiffCard(st, threadID, entry.Key, entry.DiffPaths)
	case entryWaitingMarker:
		renderWaitingMarker(st, entry.Key, entry.Title, entry.Detail, onCancel)
	case entrySummaryCard:
		renderSummaryCard(ts, entry.Key, entry.Title, entry.Detail)
	case entryErrorRow:
		var msgID string
		if entry.MessageIdx >= 0 && entry.MessageIdx < len(msgs) {
			msgID = msgs[entry.MessageIdx].ID
		}
		renderErrorRow(st, threadID, entry.Key, msgID, entry.Detail)
	case entrySetupProgress:
		renderSetupProgressCard(st, threadID)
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
	c := ui.Current()
	if st == nil {
		return
	}
	pl := st.PendingLaunch(threadID)
	if pl == nil {
		return
	}
	p := threadPalette(st)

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

	card := ui.Column().Key("setup-progress-card-"+threadID).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space12, theme.Space16), mygostyle.Gap(theme.Space12))
	if pl.Failed {
		// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
		// TODO(mygo 1.0): .Radius is an attribute now: put s.Radius(…) in the element's Style, given a signal or a function of the state
		card.Radius(theme.CardRadius).Background(p.DangerSoft)
	} else {
		theme.CardSurface(card, p)
	}

	card.Children(func() {
		// Header row: spinner or warning, title, elapsed time.
		ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.SpaceBetween), mygostyle.Gap(theme.Space8)).Children(func() {
			ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8), mygostyle.Grow(1), mygostyle.MinWidth(0)).Children(func() {
				if pl.Failed {
					theme.Icon("exclamationmark.triangle", theme.IconRow, p.DangerInk).Shrink(0)
					theme.Label(theme.Title, title, p.DangerInk).SingleLine()
				} else {
					theme.Spinner(theme.IconControl, p.AccentInk)
					theme.Label(theme.Title, title, p.Text).SingleLine()
				}
			})
			if elapsedText != "" {
				theme.Tabular(theme.Label(theme.Small, elapsedText, p.TextMuted)).SingleLine().Shrink(0)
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
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if len(pl.Steps) > 0 {
			ui.Column().Key("setup-steps-"+threadID).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space8)).Children(func() {
				for _, step := range pl.Steps {
					s := step
					ui.Row().Key("setup-step-"+threadID+"-"+s.Key).
						Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Start), mygostyle.Gap(theme.Space8)).
						Children(func() {
							ui.Row().Size(theme.IconRow+2, theme.IconRow+2).Style(mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.NoShrink(true)).Children(func() {
								switch s.Status {
								case state.LaunchStepRunning:
									theme.Spinner(12, p.AccentInk)
								case state.LaunchStepDone:
									theme.Icon("checkmark.circle.fill", theme.IconControl, p.Success)
								case state.LaunchStepError:
									theme.Icon("exclamationmark.triangle", theme.IconControl, p.DangerInk)
								default:
									// TODO(mygo 1.0): .Border(p.TextFaint) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
									ui.Box().Size(theme.Space8, theme.Space8).Style(mygostyle.Radius(theme.Space4), mygostyle.BorderWidth(theme.HairlineWidth), mygostyle.BorderColor(p.TextFaint))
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
									theme.Tabular(theme.Label(theme.Small, formatDurationMs(ms), p.TextFaint)).SingleLine().Shrink(0)
								}
							}
						})
				}
			})
		}

		// Failure details, recovery hint, and Retry or Dismiss.
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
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
					if theme.Button("setup-retry-"+pendingID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "arrow.clockwise", Label: "Retry"}).Clicked() {
						retryFn()
					}
				}
				if theme.Button("setup-dismiss-"+pendingID, theme.ButtonSpec{Variant: theme.ButtonDanger, Size: theme.SizeCompact, Icon: "xmark", Label: "Dismiss"}).Clicked() {
					st.DismissPendingLaunch(pendingID)
				}
			})
		}
	})
}

func renderCaptainBootstrapMessage(ts *chatViewState, msg protocol.Message) {
	p := theme.Current()
	key := msg.ID
	if key == "" {
		key = "bootstrap"
	}
	open := ts != nil && ts.ExpandedBootstrap[key]

	toggleText := "✦ Captain initialized · Show instructions ▸"
	if open {
		toggleText = "✦ Captain initialized · Hide instructions ▾"
	}

	ui.Column().Key("cap-boot-"+key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space8)).
		Children(func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center)).Children(func() {
				// TODO(mygo 1.0): .Height(theme.SizeCompact.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
				pill := ui.ButtonBase().Key("cap-boot-toggle-"+key).
					Style(mygostyle.Height(theme.SizeCompact.Height()), mygostyle.Padding(0, theme.Space8), mygostyle.Radius(theme.ControlRadius), mygostyle.Align(mygostyle.Center), mygostyle.Cursor(mygostyle.CursorPointer)).
					Transition(theme.HoverFade).
					Label(toggleText).
					Expanded(open)
				fg := p.TextMuted
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if pill.Hovered() {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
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
					theme.Label(theme.Small, toggleText, fg).SingleLine()
				})
			})

			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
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
					theme.CardSurface(ui.Column().Key("cap-boot-body-"+key), p).
						FillWidth().
						Padding(theme.Space12).
						Children(func() {
							theme.Label(theme.Small, body, p.TextSecondary).LineHeight(1.5)
						})
				}
			}
		})
}

func renderUserMessage(st *state.AppState, ts *chatViewState, threadID string, msgIdx int, msg protocol.Message) {
	c := ui.Current()
	p := theme.Current()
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
	msgCol := ui.Column().Key("umsg-" + msg.ID)
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	reveal := msgCol.Hovered() || msgCol.FocusWithin()
	// TODO(mygo 1.0): .Gap is an attribute now: put s.Gap(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): .AlignItems is an attribute now: put s.AlignItems(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): .FillWidth is an attribute now: put s.FillWidth(…) in the element's Style, given a signal or a function of the state
	msgCol.
		FillWidth().
		AlignItems(mygostyle.End).
		Gap(theme.Space4).
		Children(func() {
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if isEditing {
				theme.CardSurface(
					ui.Column().Key("umsg-edit-card-"+msg.ID).
						Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space12), mygostyle.Gap(theme.Space8)),
					p,
				).Radius(theme.ModalRadius).Children(func() {
					// TODO(mygo 1.0): ui.TextArea takes a signal in 1.0, not a pointer: keep ts.EditDraft in a *ui.Signal and pass it
					theme.Prose.Apply(ui.TextArea(&ts.EditDraft).
						Lines(2, 6).Key("umsg-editor-" + msg.ID).
						Style(mygostyle.Width(mygostyle.Fill)),
					)
					ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Justify(mygostyle.End), mygostyle.Gap(theme.Space6)).Children(func() {
						if theme.Button("umsg-edit-cancel-"+msg.ID, theme.ButtonSpec{Variant: theme.ButtonGhost, Label: "Cancel"}).Clicked() {
							ts.EditingMsgID = ""
							ts.EditDraft = ""
						}
						if theme.Button("umsg-edit-save-"+msg.ID, theme.ButtonSpec{Variant: theme.ButtonPrimary, Label: "Save & Branch"}).Clicked() {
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
			// TODO(mygo 1.0): .Background(p.Card) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			// TODO(mygo 1.0): .Border(p.Border) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Border(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Column().Key("umsg-bubble-"+msg.ID).
				Style(mygostyle.MaxWidth(mygostyle.Percent(77)), mygostyle.Padding(theme.Space8, theme.Space16), mygostyle.Gap(theme.Space6), mygostyle.Background(p.Card), mygostyle.BorderWidth(theme.HairlineWidth), mygostyle.BorderColor(p.Border), mygostyle.Radius(theme.ModalRadius, theme.ModalRadius, theme.Space6, theme.ModalRadius)).
				Children(func() {
					if strings.TrimSpace(msg.Text) != "" {
						// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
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
						ui.Row().Style(mygostyle.Wrap(true), mygostyle.Gap(theme.Space6)).Children(func() {
							for _, att := range msg.Attachments {
								if thumb := thumbs[att.ID]; thumb != nil {
									renderSentAttachmentThumb(st, threadID, "umsg-thumb-"+msg.ID+"-"+att.ID, att, thumb, tk)
								}
							}
						})
					}
					if len(chips) > 0 {
						ui.Row().Style(mygostyle.Wrap(true), mygostyle.Gap(theme.Space6)).Children(func() {
							for _, att := range chips {
								a := att
								chip := theme.ButtonFrame("umsg-att-"+msg.ID+"-"+a.ID, theme.ButtonSecondary, theme.SizeCompact, false).
									Label(a.Filename)
								chip.OnClick(func() { openAttachmentPane(st, threadID, a) })
								chip.Children(func() {
									theme.Icon("doc.text", 12, p.TextMuted)
									ui.Text(a.Filename).Style(mygostyle.SingleLine(true))
								})
							}
						})
					}
				})

			if msg.SteerPending {
				renderPendingSteer(st, threadID, msg.ID)
			}

			// Right-aligned strip below the bubble: actions, versions, time.
			ui.Row().Key("umsg-actions-"+msg.ID).
				Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space2)).
				Children(func() {
					if strings.TrimSpace(msg.Text) != "" {
						copyLbl, ink := "Copy", mygostyle.Color{}
						if ts.CopiedMsgID == msg.ID {
							copyLbl, ink = "Copied", p.SuccessInk
						}
						hoverReveal(ghostAction("umsg-copy-"+msg.ID, "Copy your message", copyLbl, "", ink, func() {
							// TODO(mygo 1.0): c.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
							c.Services().WriteClipboard(msg.Text)
							ts.CopiedMsgID = msg.ID
							st.PushToast(state.ToastSuccess, "Copied", "Message copied to clipboard.")
						}), reveal)
					}

					if !state.IsPendingLaunchID(threadID) {
						hoverReveal(ghostAction("umsg-edit-"+msg.ID, "Edit", "Edit", "", mygostyle.Color{}, func() {
							ts.EditingMsgID = msg.ID
							ts.EditDraft = msg.Text
						}), reveal)
						hoverReveal(ghostAction("umsg-retry-"+msg.ID, "Retry", "Retry", "", mygostyle.Color{}, func() {
							retryMessage(st, threadID, msg.ID)
						}), reveal)
						hoverReveal(ghostAction("umsg-fork-"+msg.ID, "Fork from "+msg.ID, "Fork here", "", mygostyle.Color{}, func() {
							forkThread(st, threadID, msg.ID)
						}), reveal).Tooltip("Fork thread from this message")
					}

					// Branch version switcher < 1/2 >
					if totalVersions > 1 {
						versionStep := func(key, label, icon string, enabled bool, to int) {
							b := theme.Button(key+msg.ID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: icon, Tooltip: label, Disabled: !enabled})
							if b.Clicked() {
								switchMessageVersion(st, threadID, msgIdx, to)
							}
						}
						versionStep("ver-prev-", "Previous version", "chevron.left", activeVer > 1, activeVer-1)
						theme.Tabular(theme.Label(theme.Small, fmt.Sprintf("%d/%d", activeVer, totalVersions), p.TextMuted)).SingleLine()
						versionStep("ver-next-", "Next version", "chevron.right", activeVer < totalVersions, activeVer+1)
					}

					if !msg.CreatedAt.IsZero() {
						theme.Tabular(theme.Label(theme.Small, msg.CreatedAt.Format("15:04"), p.TextFaint)).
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

	st *state.AppState,
	cs *composerState,
	th *protocol.Thread,
	threadID string,
) {
	p := threadPalette(st)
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

	// TODO(mygo 1.0): .Background(p.DangerSoft) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Column().Key("chat-err-banner-"+threadID).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space12), mygostyle.Gap(theme.Space6), mygostyle.Radius(theme.CardRadius), mygostyle.Background(p.DangerSoft), mygostyle.NoShrink(true)).
		Children(func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8)).Children(func() {
				theme.Icon("exclamationmark.triangle", theme.IconControl, p.DangerInk).Shrink(0)
				theme.Label(theme.BodyStrong, title, p.DangerInk).SingleLine()
			})
			ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space2), mygostyle.Padding(0, 0, 0, theme.IconControl+theme.Space8)).Children(func() {
				theme.Label(theme.Body, detail, p.Text)
				theme.Label(theme.Small, hint, p.TextSecondary)
			})

			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space4), mygostyle.Padding(theme.Space2, 0, 0, theme.IconControl)).Children(func() {
				if theme.Button("chat-err-retry-"+threadID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "arrow.clockwise", Label: "Retry"}).Clicked() {
					retryFailedThread(st, cs, th, threadID)
				}
				if needsModels {
					if theme.Button("chat-err-models-"+threadID, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: "gearshape", Label: "Models & Providers"}).Clicked() {
						st.Navigate(state.Route{Kind: state.RouteSettings, Section: "models"})
					}
				}
				if theme.Button("chat-err-delete-"+threadID, theme.ButtonSpec{Variant: theme.ButtonDanger, Size: theme.SizeCompact, Icon: "trash", Label: deleteLabel}).Clicked() {
					deleteFailedThread(st, th, threadID)
				}
			})
		})
}

// TODO(mygo 1.0): ui.Services is gone: take c := ui.Current() before a goroutine starts and change signals in c.Post
func renderAgentMessage(

	st *state.AppState,
	ts *chatViewState,
	threadID string,
	msg protocol.Message,
	services ui.Services,
) {
	c := ui.Current()
	p := theme.Current()
	streaming := msg.Status == "streaming"

	// Flat, unboxed markdown with a quiet footer. The model and token count
	// stay; the actions show while the message is hovered or holds the focus.
	row := ui.Column().Key("amsg-" + msg.ID)
	// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
	reveal := row.Hovered() || row.FocusWithin()
	// A row mounted fresh (thread opened, switched back to, or scrolled into
	// view) shows the text a streaming message already has at once; only text
	// arriving while the row stays mounted is revealed.
	// TODO(mygo 1.0): ui.Local is gone: make the state in the component with ui.NewSignal, and clean up with ui.OnCleanup
	live := ui.Local(row, liveRevealKey{}, func() bool { return false })
	// TODO(mygo 1.0): .Gap is an attribute now: put s.Gap(…) in the element's Style, given a signal or a function of the state
	// TODO(mygo 1.0): .FillWidth is an attribute now: put s.FillWidth(…) in the element's Style, given a signal or a function of the state
	row.
		FillWidth().
		Gap(theme.Space8).
		Children(func() {
			if strings.TrimSpace(msg.Reasoning) != "" {
				reasonKey := msg.ID
				if reasonKey == "" {
					reasonKey = "reasoning"
				}
				renderThinking("amsg-reason-"+reasonKey, msg.Reasoning, ts.reasonOpenPtr(reasonKey))
			}

			// Flat unboxed Markdown body. Stream and View share one key so a
			// settling message finishes its reveal in place, and a fresh row
			// starts with View so existing text is not replayed.
			if msg.Text != "" {
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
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
				ui.Row().Key("amsg-chips-"+msg.ID).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Gap(theme.Space6)).Children(func() {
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
						chip := theme.ButtonFrame(fmt.Sprintf("amsg-chip-%s-%d", msg.ID, i), theme.ButtonSecondary, theme.SizeCompact, false).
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
							theme.Icon(icon, 12, p.TextMuted)
							theme.Label(theme.Mono, lbl, p.TextSecondary).SingleLine()
						})
					}
				})
			}

			// Footer: live state, the model and tokens, then the actions,
			// which show while the message is hovered or holds the focus.
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space2)).Children(func() {
				ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8), mygostyle.Padding(0, theme.Space6, 0, 0)).Children(func() {
					if streaming {
						theme.ThinkingDots(8, p.AccentInk)
					}
					if msg.Status == "aborted" {
						theme.TonalChip(theme.ToneWarning, "Stopped")
					}
					if msg.ModelID != "" {
						theme.Label(theme.Small, modelDisplayName(st, "", msg.ModelID), p.TextFaint).SingleLine()
					}
					if msg.Usage != nil && msg.Usage.TotalTokens > 0 {
						theme.Tabular(theme.Label(theme.Small, formatCompactTokens(msg.Usage.TotalTokens)+" tok", p.TextFaint)).SingleLine()
					}
				})

				if strings.TrimSpace(msg.Text) != "" {
					copyLbl, icon, ink := "Copy", "doc.on.doc", mygostyle.Color{}
					if ts.CopiedMsgID == msg.ID {
						copyLbl, icon, ink = "Copied", "checkmark", p.SuccessInk
					}
					hoverReveal(ghostAction("amsg-copy-"+msg.ID, "Copy message", copyLbl, icon, ink, func() {
						services.WriteClipboard(msg.Text)
						ts.CopiedMsgID = msg.ID
						st.PushToast(state.ToastSuccess, "Copied", "Message copied to clipboard.")
					}), reveal)
					hoverReveal(ghostAction("amsg-quote-"+msg.ID, "Add message to chat", "Add to chat", "text.quote", mygostyle.Color{}, func() {
						st.AddToChat(threadID, msg.Text)
					}), reveal)
				}
			})
		})
}

// renderThinking is the reasoning disclosure: one quiet row that opens to the
// text beside a hairline.
func renderThinking(key, text string, open *bool) {
	p := theme.Current()
	ui.Column().Key(key).Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space6)).Children(func() {
		// TODO(mygo 1.0): .Height(theme.SizeCompact.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
		hdr := ui.ButtonBase().Key(key+"-toggle").
			Style(mygostyle.AlignSelf(mygostyle.Start), mygostyle.Height(theme.SizeCompact.Height()), mygostyle.Padding(0, theme.Space6, 0, 0), mygostyle.Gap(theme.Space4), mygostyle.Align(mygostyle.Center), mygostyle.Radius(theme.ControlRadius), mygostyle.Cursor(mygostyle.CursorPointer)).
			Label("Thinking").
			Expanded(*open)
		fg := p.TextMuted
		// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
		if hdr.Hovered() {
			fg = p.TextSecondary
		}
		hdr.OnClick(func() { *open = !*open })
		hdr.Children(func() {
			chev := "chevron.right"
			if *open {
				chev = "chevron.down"
			}
			theme.Icon(chev, 10, fg)
			theme.Label(theme.Small, "Thinking", fg).SingleLine()
		})
		// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
		if *open {
			// TODO(mygo 1.0): .BorderColor(p.Border) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			// TODO(mygo 1.0): a border's sides are an attribute in 1.0: s.BorderWidth(s.Pad(top, end, bottom, start).Logical()) for sides that swap right to left
			ui.Column().
				Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space2, 0, theme.Space2, theme.Space12), mygostyle.BorderColor(p.Border)).BorderStartWidth(theme.HairlineWidth).
				Children(func() {
					theme.Label(theme.Body, text, p.TextSecondary).LineHeight(1.5)
				})
		}
	})
}

func renderActivityCluster(

	st *state.AppState,
	ts *chatViewState,
	threadID, clusterKey string,
	items []protocol.TurnItem,
) {
	p := theme.Current()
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

	ui.Column().Key(clusterKey).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space8)).
		Children(func() {
			// A quiet centered summary that discloses the actions.
			ui.Row().Key(clusterKey+"-line").
				Style(mygostyle.Width(mygostyle.Fill), mygostyle.Justify(mygostyle.Center)).
				Children(func() {
					// TODO(mygo 1.0): .Height(theme.SizeCompact.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
					hdr := ui.ButtonBase().Key(clusterKey+"-hdr").
						Style(mygostyle.Height(theme.SizeCompact.Height()), mygostyle.Padding(0, theme.Space8), mygostyle.Radius(theme.ControlRadius), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space6), mygostyle.Cursor(mygostyle.CursorPointer)).
						Transition(theme.HoverFade).
						Label(summary).
						Expanded(expanded)
					fg := p.TextMuted
					// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
					if hdr.Hovered() {
						// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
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
							theme.Spinner(12, p.AccentInk)
						case failedCount > 0:
							theme.Icon("exclamationmark.triangle", 12, p.DangerInk)
						default:
							theme.Icon("checkmark", 12, fg)
						}
						theme.Tabular(theme.Label(theme.Small, summary, fg)).SingleLine()
						chev := "chevron.right"
						if expanded {
							chev = "chevron.down"
						}
						theme.Icon(chev, 10, p.TextFaint)
					})
				})

			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if expanded {
				ui.Column().Key(clusterKey + "-items").
					Style(mygostyle.Width(mygostyle.Fill)).
					Children(func() {
						// The rail runs from the first node to the last; each node
						// covers it with the panel color.
						if len(items) > 1 {
							half := theme.SizeDefault.Height() / 2
							// TODO(mygo 1.0): .Top(half) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Top(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							// TODO(mygo 1.0): .Bottom(half) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Bottom(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							// TODO(mygo 1.0): .Background(p.Border) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Box().
								Style(mygostyle.Position(mygostyle.Absolute), mygostyle.Left((toolRailWidth-theme.HairlineWidth)/2), mygostyle.Top(half), mygostyle.Bottom(half), mygostyle.Width(theme.HairlineWidth), mygostyle.Background(p.Border))
						}
						for i, item := range items {
							renderToolRow(st, ts, threadID, item, i == len(items)-1)
						}
					})
			}
		})
}

// toolRailWidth is the gutter of an expanded tool cluster: a node per action
// on a vertical hairline.
const toolRailWidth float32 = 20

func renderToolRow(st *state.AppState, ts *chatViewState, threadID string, item protocol.TurnItem, last bool) {
	p := theme.Current()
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

	ui.Row().Key("trow-"+item.ID).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Stretch), mygostyle.Gap(theme.Space8)).
		Children(func() {
			// The action's node on the rail.
			ui.Column().Style(mygostyle.Width(toolRailWidth), mygostyle.Align(mygostyle.Center), mygostyle.NoShrink(true)).Children(func() {
				// TODO(mygo 1.0): .Margin((lineH - theme.IconRow) / 2) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Margin(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): .Background(p.Canvas) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Row().Size(theme.IconRow, theme.IconRow).Style(mygostyle.Margin((lineH-theme.IconRow)/2, 0), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.Radius(theme.PillRadius), mygostyle.Background(p.Canvas)).Children(func() {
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
				// TODO(mygo 1.0): .Padding is an attribute now: put s.Padding(…) in the element's Style, given a signal or a function of the state
				body.Padding(0, 0, theme.Space2, 0)
			}
			body.Children(func() {
				// TODO(mygo 1.0): .MinHeight(lineH) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.MinHeight(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.MinHeight(lineH), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8)).Children(func() {
					ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8), mygostyle.Grow(1), mygostyle.MinWidth(0)).Children(func() {
						theme.Label(theme.BodyStrong, title, p.Text).SingleLine().Shrink(0)
						switch {
						case argPath >= 0:
							path := item.InputSummary
							// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
							arg := ui.ButtonBase().Key(fmt.Sprintf("trow-fp-%s-%d", item.ID, argPath)).
								Style(mygostyle.Shrink(1), mygostyle.MinWidth(0), mygostyle.Padding(theme.Space2, theme.Space4), mygostyle.Radius(theme.KbdRadius), mygostyle.Cursor(mygostyle.CursorPointer)).
								Transition(theme.HoverFade).
								Label("Open " + path)
							fg := p.TextMuted
							// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
							if arg.Hovered() {
								// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
								arg.Background(p.Hover)
								fg = p.TextSecondary
							}
							arg.OnClick(func() { openPath(path) })
							arg.Children(func() {
								theme.Label(theme.Mono, path, fg).SingleLine()
							})
						case item.InputSummary != "" && item.InputSummary != title:
							theme.Label(theme.Mono, item.InputSummary, p.TextMuted).SingleLine().Shrink(1).MinWidth(0)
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
								TextAlign(mygostyle.End).
								MinWidth(44).
								SingleLine()
						}
						if hasOutput {
							lbl, chev := "Output", "chevron.right"
							if showOut {
								lbl, chev = "Hide", "chevron.down"
							}
							ghostAction("trow-out-btn-"+item.ID, lbl+" "+title, lbl, chev, mygostyle.Color{}, func() {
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
					ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Wrap(true), mygostyle.Gap(theme.Space4)).Children(func() {
						for i, tp := range item.TouchedPaths {
							if i == argPath {
								continue
							}
							path := tp
							chip := theme.ButtonFrame(fmt.Sprintf("trow-fp-%s-%d", item.ID, i), theme.ButtonGhost, theme.SizeCompact, false).
								Background(p.Hover).
								Label("Open " + path)
							chip.OnClick(func() { openPath(path) })
							chip.Children(func() {
								theme.Icon("doc.text", 12, p.TextMuted)
								theme.Label(theme.Mono, path, p.TextSecondary).SingleLine()
							})
						}
					})
				}

				// Expandable live command output tail on the code surface.
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if showOut {
					// TODO(mygo 1.0): .Background(p.CodeBg) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Column().Key("trow-out-box-"+item.ID).
						Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space8, theme.Space12), mygostyle.Gap(theme.Space6), mygostyle.Radius(theme.CardRadius), mygostyle.Background(p.CodeBg)).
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
							theme.Label(theme.Mono, displayOut, outCol)

							if item.Error != "" && liveOut != "" {
								theme.Label(theme.Mono, "Error: "+item.Error, p.DangerInk)
							}

							if !ts.LoadedFullOut[item.ID] {
								loadLbl := "Load full output"
								if ts.LoadingFullOut[item.ID] {
									loadLbl = "Loading..."
								}
								ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Justify(mygostyle.End)).Children(func() {
									b := theme.Button("trow-loadfull-"+item.ID, theme.ButtonSpec{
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
	p := theme.Current()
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

	theme.CardSurface(ui.Column().Key(key), p).
		FillWidth().
		Padding(theme.Space12).
		Gap(theme.Space6).
		Children(func() {
			hdr := ui.ButtonBase().Key(key+"-toggle").
				Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.SpaceBetween), mygostyle.Gap(theme.Space8), mygostyle.Cursor(mygostyle.CursorPointer)).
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
				ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8), mygostyle.Grow(1), mygostyle.MinWidth(0)).Children(func() {
					// TODO(mygo 1.0): .Background(tc.Soft) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
					ui.Row().
						Size(theme.SizeCompact.Height(), theme.SizeCompact.Height()).
						Style(mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.Radius(theme.ControlRadius), mygostyle.Background(tc.Soft), mygostyle.NoShrink(true)).
						Children(func() {
							// TODO(mygo 1.0): .TextColor(tc.Ink) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.TextColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
							ui.Icon(notifBellSVG).Size(theme.IconControl, theme.IconControl).Style(mygostyle.TextColor(tc.Ink))
						})
					theme.Label(theme.BodyStrong, data.Title, p.Text).SingleLine().Grow(1)
				})
				ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space6), mygostyle.NoShrink(true)).Children(func() {
					theme.TonalChip(tone, data.StatusLabel)
					chev := "chevron.right"
					if expanded {
						chev = "chevron.down"
					}
					theme.Icon(chev, 10, p.TextFaint)
				})
			})

			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if !expanded {
				if data.Preview != "" {
					var previews *state.PlainPreviewCache
					if ts != nil {
						previews = &ts.NotifPreviews
					}
					theme.Label(theme.Small, previews.Text(expandKey, data.Preview), p.TextSecondary).
						Padding(0, 0, 0, theme.SizeCompact.Height()+theme.Space8).
						SingleLine()
				}
			} else {
				var mdOpts *markdown.Options
				if ts != nil {
					mdOpts = ts.MarkdownOpts
				}
				// TODO(mygo 1.0): .Padding(theme.SizeCompact.Height() + theme.Space8) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Padding(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Column().Key(key+"-body").
					Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space4, 0, 0, theme.SizeCompact.Height()+theme.Space8), mygostyle.Gap(theme.Space8)).
					Children(func() {
						// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
						markdown.View(c.Key(key+"-md"), data.FullBody, mdOpts).FillWidth()

						if data.Branch != "" || data.FromThreadID != "" {
							ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.SpaceBetween), mygostyle.Wrap(true), mygostyle.Gap(theme.Space8)).Children(func() {
								if data.Branch != "" {
									theme.Label(theme.Mono, "Branch: "+data.Branch, p.TextMuted).SingleLine()
								}
								if data.FromThreadID != "" {
									targetID := data.FromThreadID
									if theme.Button(key+"-open-crew", theme.ButtonSpec{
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

	st *state.AppState,
	threadID, key string,
	item protocol.TurnItem,
) {
	p := theme.Current()
	liveOut := ""
	if st != nil {
		liveOut = st.CommandOutputs[item.ID]
	}
	vis, _ := state.ParseHTMLVisualTurnItem(item, liveOut)
	hasURL := strings.TrimSpace(vis.FileURL) != ""

	card := theme.CardSurface(ui.Row().Key(key), p).
		FillWidth().
		Padding(theme.Space12).
		AlignItems(mygostyle.Center).
		Justify(mygostyle.SpaceBetween).
		Gap(theme.Space12)

	card.Children(func() {
		ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space12), mygostyle.Grow(1), mygostyle.MinWidth(0)).Children(func() {
			// TODO(mygo 1.0): .Background(p.AccentSoft) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
			ui.Row().
				Size(theme.SizeLarge.Height(), theme.SizeLarge.Height()).
				Style(mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.Center), mygostyle.Radius(theme.RowRadius), mygostyle.Background(p.AccentSoft), mygostyle.NoShrink(true)).
				Children(func() {
					theme.Icon("sparkles", theme.IconRow, p.AccentInk)
				})

			ui.Column().Style(mygostyle.Grow(1), mygostyle.MinWidth(0), mygostyle.Gap(theme.Space2)).Children(func() {
				ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Wrap(true), mygostyle.Gap(theme.Space6)).Children(func() {
					theme.Label(theme.BodyStrong, vis.Title, p.Text).SingleLine()
					theme.TonalChip(theme.ToneAccent, "Interactive Visual")
				})
				if vis.Description != "" {
					theme.Label(theme.Small, vis.Description, p.TextSecondary)
				}
			})
		})

		b := theme.Button(key+"-open-visual", theme.ButtonSpec{
			Variant:  theme.ButtonPrimary,
			Icon:     "sparkles",
			Label:    "Open Visual",
			Disabled: !hasURL,
		})
		if !hasURL {
			b.Style(ui.LiveOpacity(0.45))
		}
		if b.Clicked() && hasURL {
			st.OpenVisualArtifact(threadID, vis.FileURL, vis.Title)
		}
	})
}

// renderDiffCard renders an inline DiffCard that jumps to the Diffs pane when clicked.
func renderDiffCard(st *state.AppState, threadID, key string, paths []string) {
	p := theme.Current()
	primary := ""
	if len(paths) > 0 {
		primary = paths[0]
	}
	title := primary

	card := theme.CardButton(key).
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
		ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space2)).Children(func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8)).Children(func() {
				theme.Icon("doc.on.doc", theme.IconControl, p.TextMuted).Shrink(0)
				theme.Label(theme.Mono, title, p.Text).SingleLine().Grow(1).MinWidth(0)
				// TODO(mygo 1.0): .Height(theme.SizeCompact.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): .Background(hoverFill(card.Hovered(), p)) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Row().
					Style(mygostyle.Height(theme.SizeCompact.Height()), mygostyle.Padding(0, theme.Space8), mygostyle.Radius(theme.ControlRadius), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space4), mygostyle.NoShrink(true), mygostyle.Background(hoverFill(card.Hovered(), p))).
					Children(func() {
						theme.Label(theme.SmallStrong, "View diff", viewFg).SingleLine()
						theme.Icon("chevron.right", 10, viewFg)
					})
			})
			if len(paths) > 1 {
				ui.Column().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space2), mygostyle.Padding(0, 0, theme.Space6, theme.IconControl+theme.Space8)).Children(func() {
					for _, path := range paths[1:] {
						theme.Label(theme.Mono, path, p.TextMuted).SingleLine()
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
	p := threadPalette(st)
	if strings.TrimSpace(title) == "" {
		title = "Thinking…"
	}
	ui.Row().Key(key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space4, 0), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.SpaceBetween), mygostyle.Gap(theme.Space8)).
		Children(func() {
			ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8), mygostyle.Grow(1), mygostyle.MinWidth(0)).Children(func() {
				// TODO(mygo 1.0): c.Key is gone: give an element its key with .Key(k), and keyed rows with ui.For
				dot := theme.Dot(c.Key(key+"-dot"), p.Accent)
				// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
				if !c.Preferences().ReduceMotion {
					pulse := dot.Loop("thinking-dot", 1400*time.Millisecond, ui.Bounce(theme.EaseInOut))
					dot.Style(ui.LiveOpacity(0.45 + 0.55*pulse))
				}
				theme.ShimmerText(title, theme.Small.Spec().Size, p.TextMuted, p.Text)
				if detail != "" {
					theme.Label(theme.Small, detail, p.TextFaint).SingleLine().Shrink(0)
				}
			})
			if onCancel != nil {
				ghostAction(key+"-cancel", "Cancel active run", "Cancel", "", mygostyle.Color{}, onCancel)
			}
		})
}

func renderSummaryCard(ts *chatViewState, key, title, detail string) {
	p := theme.Current()
	open := ts != nil && ts.ExpandedSummary[key]

	// A quiet centered divider that discloses the summary.
	ui.Column().Key(key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Gap(theme.Space8)).
		Children(func() {
			ui.Row().Style(mygostyle.Width(mygostyle.Fill), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space12)).Children(func() {
				// TODO(mygo 1.0): .Background(p.Hairline) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(mygostyle.Grow(1), mygostyle.Height(theme.HairlineWidth), mygostyle.Background(p.Hairline))
				// TODO(mygo 1.0): .Height(theme.SizeCompact.Height()) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Height(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): transitions are the attribute ui.Animate(&ui.Transition{…}), with s.Enter(…) and s.Exit(…), in 1.0
				row := ui.ButtonBase().Key(key+"-toggle").
					Style(mygostyle.Height(theme.SizeCompact.Height()), mygostyle.Padding(0, theme.Space8), mygostyle.Radius(theme.ControlRadius), mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space6), mygostyle.NoShrink(true), mygostyle.Cursor(mygostyle.CursorPointer)).
					Transition(theme.HoverFade).
					Label(title).
					Expanded(open)
				fg := p.TextMuted
				// TODO(mygo 1.0): Hovered() is gone: style the hover with s.Hover(…), or follow it with .OnHover(func(in bool) { … })
				if row.Hovered() {
					// TODO(mygo 1.0): .Background is an attribute now: put s.Background(…) in the element's Style, given a signal or a function of the state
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
					theme.Icon("arrow.down.right.and.arrow.up.left", 11, fg)
					theme.Label(theme.Small, title, fg).SingleLine()
					chev := "chevron.right"
					if open {
						chev = "chevron.down"
					}
					theme.Icon(chev, 10, p.TextFaint)
				})
				// TODO(mygo 1.0): .Background(p.Hairline) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				ui.Box().Style(mygostyle.Grow(1), mygostyle.Height(theme.HairlineWidth), mygostyle.Background(p.Hairline))
			})
			// TODO(mygo 1.0): this if runs once, as the view is made: if it depends on state, use ui.Show, ui.For or ui.Dynamic
			if open && detail != "" {
				// TODO(mygo 1.0): .BorderColor(p.Border) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.BorderColor(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
				// TODO(mygo 1.0): a border's sides are an attribute in 1.0: s.BorderWidth(s.Pad(top, end, bottom, start).Logical()) for sides that swap right to left
				ui.Column().
					Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space2, 0, theme.Space2, theme.Space12), mygostyle.BorderColor(p.Border)).BorderStartWidth(theme.HairlineWidth).
					Children(func() {
						theme.Label(theme.Body, detail, p.TextSecondary)
					})
			}
		})
}

func renderErrorRow(st *state.AppState, threadID, key, msgID, detail string) {
	p := theme.Current()
	detail = strings.TrimSpace(detail)
	if detail == "" {
		detail = "An unexpected error occurred during this run."
	}
	// TODO(mygo 1.0): .Background(p.DangerSoft) became an attribute of a style made once, as the view runs once: if it changes, give the attribute a signal or a function reading signals, s.Background(func() … {…}), or the style s.Dynamic(func() s.Attr {…})
	ui.Row().Key(key).
		Style(mygostyle.Width(mygostyle.Fill), mygostyle.Padding(theme.Space8, theme.Space8, theme.Space8, theme.Space12), mygostyle.Radius(theme.CardRadius), mygostyle.Background(p.DangerSoft), mygostyle.Align(mygostyle.Center), mygostyle.Justify(mygostyle.SpaceBetween), mygostyle.Gap(theme.Space12)).
		Children(func() {
			ui.Row().Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space8), mygostyle.Grow(1), mygostyle.MinWidth(0)).Children(func() {
				theme.Icon("exclamationmark.triangle", theme.IconControl, p.DangerInk).Shrink(0)
				theme.Label(theme.Body, detail, p.DangerInk).Grow(1).Basis(0)
			})
			if msgID != "" {
				if theme.Button(key+"-retry", theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Label: "Retry"}).Clicked() {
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
func renderPendingSteer(st *state.AppState, threadID, msgID string) {
	p := theme.Current()
	ui.Row().Key("umsg-steer-pending-"+msgID).
		Style(mygostyle.Align(mygostyle.Center), mygostyle.Gap(theme.Space6)).
		Children(func() {
			theme.Icon("clock", 12, p.TextMuted)
			theme.Label(theme.Small, pendingSteerNote, p.TextMuted).SingleLine()
			if theme.Button("umsg-steer-interrupt-"+msgID, theme.ButtonSpec{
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
