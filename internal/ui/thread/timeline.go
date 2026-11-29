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

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"

	"capy/internal/protocol"
	"capy/internal/ui/state"
	"capy/internal/ui/theme"
	"capy/internal/ui/tile"
)

type timelineEntryKind uint8

const (
	entryUserMessage timelineEntryKind = iota
	entryAgentMessage
	entryActivityCluster
	entryDiffCard
	entryWaitingMarker
	entrySummaryCard
	entryErrorRow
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
	ListState       ui.ListState
	ExpandedCluster map[string]bool
	ExpandedToolOut map[string]bool
	ExpandedReason  map[string]bool
	ExpandedSummary map[string]bool
	LoadedFullOut   map[string]bool
	LoadingFullOut  map[string]bool
	EditingMsgID    string
	EditDraft       string
	CopiedMsgID     string
	MarkdownOpts    *markdown.Options
	MarkdownDark    bool
	HistoryLoaded   bool
	HistoryLoading  bool
	LastConn        state.ConnectionStatus
}

type chatViewStateKey struct{}

func newChatViewState() chatViewState {
	return chatViewState{
		ListState: ui.ListState{
			FollowEnd: true,
		},
		ExpandedCluster: make(map[string]bool),
		ExpandedToolOut: make(map[string]bool),
		ExpandedReason:  make(map[string]bool),
		ExpandedSummary: make(map[string]bool),
		LoadedFullOut:   make(map[string]bool),
		LoadingFullOut:  make(map[string]bool),
	}
}

// ThreadWorkspaceView renders Capy's full tiling workspace for threadID, wiring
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

// ChatView renders Capy's complete Thread Chat column:
//   - Virtualized ui.List timeline with FollowEnd auto-scroll + floating ScrollToEndPill
//   - UserMessage (edit, retry, < 1/N > branch version switcher)
//   - AgentMessage (live markdown.Stream / markdown.View, reasoning disclosure, copy, file/PR chips)
//   - Collapsible ActivityCluster / ToolRow (forming/running/done/failed + Spinner + live output tail + Load full output)
//   - Inline DiffCard (click jumps to Diffs pane)
//   - WaitingMarker (subagent/operation status + cancel)
//   - SummaryCard / CompactionMarker and ErrorRow
//   - Right-edge ChatMinimap jump rail
//   - Inline Takeover cards (Clarify, Permission, EnvRequest)
//   - MessageQueue + Rich Composer + ComposerFooter
func ChatView(c *ui.Context, st *state.AppState, threadID string) ui.Element {
	if st == nil {
		st = state.NewAppState(nil)
	}
	p := theme.Current(c)
	services := c.Services()

	root := ui.Column(c.Key("chat-view-"+threadID)).
		Grow(1).
		Fill().
		Background(p.Panel).
		Clip()

	ts := ui.Local(root, chatViewStateKey{}, newChatViewState)
	cs := ui.Local(root, composerStateKey{}, func() composerState {
		return composerState{}
	})
	resolveComposerDefaults(cs, st, threadID)

	// Maintain theme-synced markdown.Options for streaming & settled messages.
	if ts.MarkdownOpts == nil || ts.MarkdownDark != p.Dark {
		ts.MarkdownDark = p.Dark
		ts.MarkdownOpts = buildMarkdownOptions(c, st, threadID, p, services)
	}

	// Lazily load persisted thread history (messages, turn items, pending requests,
	// queued messages) from the daemon when opening a thread or reconnecting.
	if st.Connection == state.ConnConnected && ts.LastConn != state.ConnConnected {
		ts.HistoryLoaded = false
	}
	ts.LastConn = st.Connection
	if threadID != "" && st.Backend != nil && st.Connection == state.ConnConnected && !ts.HistoryLoaded && !ts.HistoryLoading {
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
		// 0. Compact thread action header (title, plan mode badge, Fork & Rollback actions)
		renderThreadActionHeader(c, st, cs, th, threadID, forkCurrentThread, func() {
			rollbackCurrentThread("")
		})

		// 1. Timeline area (virtualized List + right-edge ChatMinimap + floating ScrollToEndPill)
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
						Padding(10, 14, 16, 14).
						Gap(10).
						Rows(func(row ui.ListRow) {
							entry := entries[row.Index]
							renderTimelineRow(row.Context, st, ts, threadID, entry, stopActiveRun, services)
						})

					// Floating ScrollToEndPill when scrolled up from the end.
					if !ts.ListState.AtEnd() {
						pillWrap := ui.Row(c.Key("scroll-end-wrap-"+threadID)).
							Absolute().
							Bottom(12).
							Left(0).
							Right(0).
							Justify(ui.Center)
						pillWrap.Children(func() {
							pill := ui.ButtonBase(c.Key("scroll-end-pill-"+threadID)).
								Height(28).
								Padding(0, 12).
								Radius(theme.PillRadius).
								Background(p.SurfaceElevated).
								Border(1, p.BorderStrong).
								AlignItems(ui.Center).
								Gap(6).
								Label("Scroll to latest")
							if pill.Hovered() {
								pill.Background(p.SurfaceHover)
							}
							pill.OnClick(func() {
								ts.ListState.FollowEnd = true
								ts.ListState.ScrollToEnd()
							})
							pill.Children(func() {
								theme.Icon(c, "chevron.down", 11, p.Accent)
								ui.Text(c, "Jump to latest").FontSize(11.5).Bold().TextColor(p.Text).SingleLine()
							})
						})
					}
				}
			})

			// Right-edge ChatMinimap jump rail
			if len(entries) > 0 {
				renderChatMinimap(c, ts, threadID, entries)
			}
		})

		// 2. Bottom dock: Takeovers + MessageQueue + Rich Composer + ComposerFooter
		dock := ui.Column(c.Key("chat-dock-"+threadID)).
			FillWidth().
			Padding(6, 14, 10, 14).
			Gap(8).
			Background(p.Panel).
			Shrink(0)

		dock.Children(func() {
			renderTakeoverStack(c, st, threadID)
			renderMessageQueue(c, st, threadID)
			renderComposer(c, st, cs, composerOptions{
				KeyPrefix:   "chat-" + threadID,
				ThreadID:    threadID,
				IsHome:      false,
				IsRunning:   isRunning,
				SubmitLabel: "Send",
				OnSubmit: func(text string) {
					sendThreadMessage(st, cs, threadID, text, isRunning)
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
		MinHeight(34).
		Padding(4, 14).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(8).
		Background(p.Surface).
		Shrink(0).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(7).Grow(1).Children(func() {
				ui.Text(c, title).FontSize(12).Bold().TextColor(p.Text).SingleLine()
				if inPlanMode {
					theme.Badge(c, "Plan mode", p.Info, p.InfoSoft)
				}
			})
			ui.Row(c).AlignItems(ui.Center).Gap(5).Shrink(0).Children(func() {
				forkBtn := ui.ButtonBase(c.Key("chat-hdr-fork-"+threadID)).
					Height(24).
					Padding(0, 8).
					Radius(5).
					Background(p.Panel).
					Border(1, p.BorderSubtle).
					AlignItems(ui.Center).
					Gap(4).
					Tooltip("Fork thread into a new conversation (/fork)").
					Label("Fork thread")
				if forkBtn.Hovered() {
					forkBtn.Background(p.SurfaceHover)
				}
				forkBtn.OnClick(func() {
					if onFork != nil {
						onFork()
					}
				})
				forkBtn.Children(func() {
					theme.Icon(c, "arrow.triangle.branch", 11, p.TextMuted)
					ui.Text(c, "Fork").FontSize(11).TextColor(p.TextSecondary).SingleLine()
				})

				rbBtn := ui.ButtonBase(c.Key("chat-hdr-rollback-"+threadID)).
					Height(24).
					Padding(0, 8).
					Radius(5).
					Background(p.Panel).
					Border(1, p.BorderSubtle).
					AlignItems(ui.Center).
					Gap(4).
					Tooltip("Rollback workspace to latest checkpoint (/rollback)").
					Label("Rollback")
				if rbBtn.Hovered() {
					rbBtn.Background(p.SurfaceHover)
				}
				rbBtn.OnClick(func() {
					if onRollback != nil {
						onRollback()
					}
				})
				rbBtn.Children(func() {
					theme.Icon(c, "arrow.uturn.backward", 11, p.TextMuted)
					ui.Text(c, "Rollback").FontSize(11).TextColor(p.TextSecondary).SingleLine()
				})
			})
		})
	theme.Divider(c)
}

func buildMarkdownOptions(
	c *ui.Context,
	st *state.AppState,
	threadID string,
	p theme.Palette,
	services ui.Services,
) *markdown.Options {
	def := markdown.DefaultTheme(c.Theme())
	def.FontSize = 13.5
	def.Text = p.Text
	def.Muted = p.TextMuted
	def.Link = p.Accent
	def.Strong = p.Text
	def.Code = p.Text
	def.CodeBackground = p.CodeBg
	def.CodeBlockBackground = p.CodeBg
	def.CodeBlockBorder = p.BorderSubtle
	def.QuoteBar = p.Accent.Alpha(0.45)
	def.QuoteText = p.TextSecondary
	def.TableBorder = p.Border
	def.TableHeader = p.Surface
	def.Checkbox = p.Accent

	return &markdown.Options{
		Theme: def,
		CodeLink: func(code string) (string, bool) {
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
			switch {
			case strings.HasPrefix(dest, "file:"):
				raw := strings.TrimPrefix(dest, "file:")
				cleanPath := strings.SplitN(raw, ":", 2)[0]
				st.OpenPaneTab(threadID, "", state.PaneTab{
					Kind:     state.PaneFile,
					Title:    filepath.Base(cleanPath),
					Path:     cleanPath,
					Closable: true,
				})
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
	var orphanItems []protocol.TurnItem

	msgIDSet := make(map[string]bool, len(msgs))
	runLastMsg := make(map[string]string)
	for _, m := range msgs {
		msgIDSet[m.ID] = true
		if m.Role == protocol.RoleAssistant && m.RunID != "" {
			runLastMsg[m.RunID] = m.ID
		}
	}

	for _, it := range items {
		switch {
		case it.MessageID != "" && msgIDSet[it.MessageID]:
			byMsg[it.MessageID] = append(byMsg[it.MessageID], it)
		case it.RunID != "" && runLastMsg[it.RunID] != "":
			byRun[runLastMsg[it.RunID]] = append(byRun[runLastMsg[it.RunID]], it)
		default:
			orphanItems = append(orphanItems, it)
		}
	}

	entries := make([]timelineEntry, 0, len(msgs)+len(items)+2)

	appendItemsEntries := func(keySuffix string, group []protocol.TurnItem) {
		if len(group) == 0 {
			return
		}
		entries = append(entries, timelineEntry{
			Key:        "cluster-" + keySuffix,
			Kind:       entryActivityCluster,
			MessageIdx: -1,
			Items:      group,
		})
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

	hasStreamingAssistant := false
	for i, m := range msgs {
		if m.Role == protocol.RoleAssistant && m.Status == "streaming" {
			hasStreamingAssistant = true
		}

		// Attach tool items belonging to this assistant turn right before the response text.
		attached := append(slices.Clone(byMsg[m.ID]), byRun[m.ID]...)
		if len(attached) > 0 {
			appendItemsEntries(m.ID, attached)
		}

		switch {
		case isCompactionMessage(m):
			entries = append(entries, timelineEntry{
				Key:        "summary-" + m.ID,
				Kind:       entrySummaryCard,
				MessageIdx: i,
				Title:      "Context compacted",
				Detail:     m.Text,
			})
		case isErrorMessage(m):
			entries = append(entries, timelineEntry{
				Key:        "err-" + m.ID,
				Kind:       entryErrorRow,
				MessageIdx: i,
				Detail:     m.Text,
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

	if len(orphanItems) > 0 {
		appendItemsEntries("orphan", orphanItems)
	}

	// Show general WaitingMarker when thread is actively working without a streaming reply yet.
	if th != nil && th.Status == protocol.ThreadStatusWorking && !hasStreamingAssistant {
		entries = append(entries, timelineEntry{
			Key:        "wait-active-" + threadID,
			Kind:       entryWaitingMarker,
			MessageIdx: -1,
			Title:      "Agent is thinking...",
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
	case entryAgentMessage:
		if entry.MessageIdx >= 0 && entry.MessageIdx < len(msgs) {
			renderAgentMessage(c, st, ts, threadID, msgs[entry.MessageIdx], services)
		}
	case entryActivityCluster:
		renderActivityCluster(c, st, ts, threadID, entry.Key, entry.Items)
	case entryDiffCard:
		renderDiffCard(c, st, threadID, entry.Key, entry.DiffPaths)
	case entryWaitingMarker:
		renderWaitingMarker(c, entry.Key, entry.Title, entry.Detail, onCancel)
	case entrySummaryCard:
		renderSummaryCard(c, ts, entry.Key, entry.Title, entry.Detail)
	case entryErrorRow:
		var msgID string
		if entry.MessageIdx >= 0 && entry.MessageIdx < len(msgs) {
			msgID = msgs[entry.MessageIdx].ID
		}
		renderErrorRow(c, st, threadID, entry.Key, msgID, entry.Detail)
	}
}

func renderUserMessage(c *ui.Context, st *state.AppState, ts *chatViewState, threadID string, msgIdx int, msg protocol.Message) {
	p := theme.Current(c)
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

	ui.Column(c.Key("umsg-"+msg.ID)).
		FillWidth().
		Padding(10, 12).
		Gap(6).
		Radius(theme.PanelRadius).
		Background(p.Surface).
		Border(1, p.BorderSubtle).
		Children(func() {
			// Header row: You + timestamp + version switcher + Edit / Retry
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					theme.Icon(c, "person.crop.circle", 13, p.Accent)
					ui.Text(c, "You").FontSize(12).Bold().TextColor(p.Text).SingleLine()
					if !msg.CreatedAt.IsZero() {
						ui.Text(c, msg.CreatedAt.Format("15:04")).FontSize(11).TextColor(p.TextFaint).SingleLine()
					}
				})

				ui.Row(c).AlignItems(ui.Center).Gap(4).Children(func() {
					// Branch version switcher < 1/2 >
					if totalVersions > 1 {
						prevBtn := ui.ButtonBase(c.Key("ver-prev-"+msg.ID)).
							Size(22, 22).
							Center().
							Radius(4).
							Disabled(activeVer <= 1).
							Label("Previous version")
						if prevBtn.Hovered() && activeVer > 1 {
							prevBtn.Background(p.SurfaceHover)
						}
						prevBtn.OnClick(func() {
							switchMessageVersion(st, threadID, msgIdx, activeVer-1)
						})
						prevBtn.Children(func() {
							theme.Icon(c, "chevron.left", 10, p.TextMuted)
						})

						ui.Text(c, fmt.Sprintf("%d/%d", activeVer, totalVersions)).
							FontSize(11).
							Bold().
							TextColor(p.TextSecondary).
							FontFeatures("tnum").
							SingleLine()

						nextBtn := ui.ButtonBase(c.Key("ver-next-"+msg.ID)).
							Size(22, 22).
							Center().
							Radius(4).
							Disabled(activeVer >= totalVersions).
							Label("Next version")
						if nextBtn.Hovered() && activeVer < totalVersions {
							nextBtn.Background(p.SurfaceHover)
						}
						nextBtn.OnClick(func() {
							switchMessageVersion(st, threadID, msgIdx, activeVer+1)
						})
						nextBtn.Children(func() {
							theme.Icon(c, "chevron.right", 10, p.TextMuted)
						})
					}

					if !isEditing {
						editBtn := ui.ButtonBase(c.Key("umsg-edit-"+msg.ID)).
							Height(22).
							Padding(0, 6).
							Radius(4).
							AlignItems(ui.Center).
							Label("Edit")
						if editBtn.Hovered() {
							editBtn.Background(p.SurfaceHover)
						}
						editBtn.OnClick(func() {
							ts.EditingMsgID = msg.ID
							ts.EditDraft = msg.Text
						})
						editBtn.Children(func() {
							ui.Text(c, "Edit").FontSize(11).TextColor(p.TextMuted).SingleLine()
						})

						retryBtn := ui.ButtonBase(c.Key("umsg-retry-"+msg.ID)).
							Height(22).
							Padding(0, 6).
							Radius(4).
							AlignItems(ui.Center).
							Label("Retry")
						if retryBtn.Hovered() {
							retryBtn.Background(p.SurfaceHover)
						}
						retryBtn.OnClick(func() {
							retryMessage(st, threadID, msg.ID)
						})
						retryBtn.Children(func() {
							ui.Text(c, "Retry").FontSize(11).TextColor(p.TextMuted).SingleLine()
						})

						forkMsgBtn := ui.ButtonBase(c.Key("umsg-fork-"+msg.ID)).
							Height(22).
							Padding(0, 6).
							Radius(4).
							AlignItems(ui.Center).
							Tooltip("Fork thread from this message").
							Label("Fork from " + msg.ID)
						if forkMsgBtn.Hovered() {
							forkMsgBtn.Background(p.SurfaceHover)
						}
						forkMsgBtn.OnClick(func() {
							forkThread(st, threadID, msg.ID)
						})
						forkMsgBtn.Children(func() {
							ui.Text(c, "Fork here").FontSize(11).TextColor(p.TextMuted).SingleLine()
						})
					}
				})
			})

			// Body or inline editor
			if isEditing {
				ui.TextArea(c.Key("umsg-editor-"+msg.ID), &ts.EditDraft).
					FillWidth().
					Lines(2, 6).
					FontSize(13)
				ui.Row(c).FillWidth().Justify(ui.End).Gap(6).Children(func() {
					ui.Button(c.Key("umsg-edit-cancel-"+msg.ID), "Cancel").
						Height(26).
						FontSize(12).
						OnClick(func() {
							ts.EditingMsgID = ""
							ts.EditDraft = ""
						})
					ui.PrimaryButton(c.Key("umsg-edit-save-"+msg.ID), "Save & Branch").
						Height(26).
						Padding(0, 10).
						FontSize(12).
						OnClick(func() {
							saveEditedMessage(st, threadID, msgIdx, strings.TrimSpace(ts.EditDraft))
							ts.EditingMsgID = ""
							ts.EditDraft = ""
						})
				})
			} else {
				ui.Text(c, msg.Text).FontSize(13.5).TextColor(p.Text)
			}

			// Attachment chips
			if len(msg.Attachments) > 0 {
				ui.Row(c).FillWidth().Wrap().Gap(6).Children(func() {
					for _, att := range msg.Attachments {
						a := att
						chip := ui.ButtonBase(c.Key("umsg-att-"+msg.ID+"-"+a.ID)).
							Padding(2, 7).
							Radius(theme.PillRadius).
							Background(p.Panel).
							Border(1, p.BorderSubtle).
							AlignItems(ui.Center).
							Gap(4).
							Label(a.Filename)
						chip.OnClick(func() {
							st.OpenPaneTab(threadID, "", state.PaneTab{
								Kind:       state.PaneAttachment,
								Title:      a.Filename,
								ResourceID: a.ID,
								Path:       a.LocalPath,
								Closable:   true,
							})
						})
						chip.Children(func() {
							theme.Icon(c, "doc.text", 11, p.Accent)
							ui.Text(c, a.Filename).FontSize(11).TextColor(p.TextSecondary).SingleLine()
						})
					}
				})
			}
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
	if th, ok := st.FindThread(threadID); ok {
		th.Status = protocol.ThreadStatusWorking
	}
	st.PushToast(state.ToastInfo, "Retrying turn", "Regenerating assistant response.")
	runBackend(st, func(ctx context.Context) error {
		return st.Backend.Call(ctx, protocol.MethodMessageRetry, protocol.MessageRetryParams{
			ThreadID:  threadID,
			MessageID: msgID,
		}, nil)
	}, nil)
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

	ui.Column(c.Key("amsg-"+msg.ID)).
		FillWidth().
		Padding(6, 4).
		Gap(8).
		Children(func() {
			// Header: Agent icon + model label + streaming indicator
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					theme.IconFilled(c, "sparkles", 13, p.Accent)
					label := "Capy"
					if msg.ModelID != "" {
						label = modelDisplayName(st, "", msg.ModelID)
					}
					ui.Text(c, label).FontSize(12).Bold().TextColor(p.Text).SingleLine()
					if streaming {
						theme.ThinkingDots(c, 8, p.Accent)
					}
					if msg.Status == "aborted" {
						theme.Badge(c, "Stopped", p.Warning, p.WarningSoft)
					}
				})

				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					if msg.Usage != nil && msg.Usage.TotalTokens > 0 {
						ui.Text(c, formatCompactTokens(msg.Usage.TotalTokens)+" tok").
							FontSize(11).
							TextColor(p.TextFaint).
							FontFeatures("tnum").
							SingleLine()
					}
					copied := ts.CopiedMsgID == msg.ID
					copyLbl := "Copy"
					if copied {
						copyLbl = "Copied"
					}
					copyBtn := ui.ButtonBase(c.Key("amsg-copy-"+msg.ID)).
						Height(22).
						Padding(0, 7).
						Radius(5).
						AlignItems(ui.Center).
						Gap(4).
						Label("Copy message")
					if copyBtn.Hovered() {
						copyBtn.Background(p.SurfaceHover)
					}
					copyBtn.OnClick(func() {
						services.WriteClipboard(msg.Text)
						ts.CopiedMsgID = msg.ID
						st.PushToast(state.ToastSuccess, "Copied", "Message copied to clipboard.")
					})
					copyBtn.Children(func() {
						icon := "doc.on.doc"
						fg := p.TextMuted
						if copied {
							icon = "checkmark"
							fg = p.Success
						}
						theme.Icon(c, icon, 11, fg)
						ui.Text(c, copyLbl).FontSize(11).TextColor(fg).SingleLine()
					})
				})
			})

			// Optional collapsible Reasoning / Thinking block
			if strings.TrimSpace(msg.Reasoning) != "" {
				open := ts.ExpandedReason[msg.ID]
				ui.Collapsible(c.Key("amsg-reason-"+msg.ID), "Thinking", &open, func() {
					ui.Column(c).
						FillWidth().
						Padding(8, 10).
						Radius(theme.ControlRadius).
						Background(p.Surface).
						Border(1, p.BorderSubtle).
						Children(func() {
							ui.Text(c, msg.Reasoning).FontSize(12).TextColor(p.TextMuted)
						})
				})
				ts.ExpandedReason[msg.ID] = open
			}

			// Markdown body: Stream while live streaming, View when settled
			if msg.Text != "" {
				if streaming {
					markdown.Stream(c.Key("md-stream-"+msg.ID), msg.Text, ts.MarkdownOpts).FillWidth()
				} else {
					markdown.View(c.Key("md-view-"+msg.ID), msg.Text, ts.MarkdownOpts).FillWidth()
				}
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
							Radius(theme.PillRadius).
							Background(p.Surface).
							Border(1, p.BorderSubtle).
							AlignItems(ui.Center).
							Gap(5).
							Label(lbl)
						if chip.Hovered() {
							chip.Background(p.SurfaceHover).Border(1, p.Border)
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
							theme.Icon(c, icon, 11, p.Accent)
							ui.Text(c, lbl).Font("monospace").FontSize(11).TextColor(p.TextSecondary).SingleLine()
						})
					}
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

	// Default expanded while tools are running, or explicitly toggled by user.
	expanded, set := ts.ExpandedCluster[clusterKey]
	if !set {
		expanded = runningCount > 0
	}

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
		Radius(theme.ControlRadius + 2).
		Background(p.Surface).
		Border(1, p.BorderSubtle).
		Clip().
		Children(func() {
			// Cluster header disclosure toggle
			hdr := ui.ButtonBase(c.Key(clusterKey+"-hdr")).
				FillWidth().
				Padding(7, 10).
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(8).
				Label(summary)
			if hdr.Hovered() {
				hdr.Background(p.SurfaceHover)
			}
			hdr.OnClick(func() {
				ts.ExpandedCluster[clusterKey] = !expanded
			})
			hdr.Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(7).Children(func() {
					switch {
					case runningCount > 0:
						theme.Spinner(c, 13, p.Accent)
					case failedCount > 0:
						theme.Icon(c, "exclamationmark.triangle", 13, p.Danger)
					default:
						theme.Icon(c, "checkmark", 13, p.Success)
					}
					ui.Text(c, summary).FontSize(12).Bold().TextColor(p.TextSecondary).SingleLine()
				})
				chev := "chevron.right"
				if expanded {
					chev = "chevron.down"
				}
				theme.Icon(c, chev, 11, p.TextMuted)
			})

			if expanded {
				theme.Divider(c)
				ui.Column(c.Key(clusterKey+"-items")).FillWidth().Padding(6, 10, 8, 10).Gap(6).Children(func() {
					for _, item := range items {
						renderToolRow(c, st, ts, threadID, item)
					}
				})
			}
		})
}

func renderToolRow(c *ui.Context, st *state.AppState, ts *chatViewState, threadID string, item protocol.TurnItem) {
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
	showOut := ts.ExpandedToolOut[item.ID]

	ui.Column(c.Key("trow-"+item.ID)).
		FillWidth().
		Padding(6, 8).
		Gap(5).
		Radius(theme.ControlRadius).
		Background(p.Panel).
		Border(1, p.BorderSubtle).
		Children(func() {
			// Top line: icon + title + phase badge / spinner + duration + expand output toggle
			ui.Row(c).FillWidth().AlignItems(ui.Center).Justify(ui.SpaceBetween).Gap(8).Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Grow(1).Children(func() {
					if item.Phase == protocol.TurnPhaseForming || item.Phase == protocol.TurnPhaseRunning {
						theme.Spinner(c, 12, p.Accent)
					} else {
						icon, col := toolKindMeta(item.Kind, item.Phase, p)
						theme.Icon(c, icon, 12, col)
					}
					ui.Text(c, title).FontSize(12).Bold().TextColor(p.Text).SingleLine()
					if item.InputSummary != "" {
						ui.Text(c, item.InputSummary).Font("monospace").FontSize(11).TextColor(p.TextMuted).SingleLine()
					}
				})

				ui.Row(c).AlignItems(ui.Center).Gap(5).Shrink(0).Children(func() {
					phaseFg, phaseBg := toolPhaseColors(item.Phase, p)
					theme.Badge(c, string(item.Phase), phaseFg, phaseBg)
					if item.DurationMs > 0 {
						ui.Text(c, formatDurationMs(item.DurationMs)).
							FontSize(10.5).
							TextColor(p.TextFaint).
							FontFeatures("tnum").
							SingleLine()
					}
					if item.ExitCode != nil {
						ecFg, ecBg := p.Success, p.SuccessSoft
						if *item.ExitCode != 0 {
							ecFg, ecBg = p.Danger, p.DangerSoft
						}
						theme.Badge(c, "exit "+strconv.Itoa(*item.ExitCode), ecFg, ecBg)
					}
					if hasOutput {
						lbl := "Output"
						if showOut {
							lbl = "Hide"
						}
						btn := ui.ButtonBase(c.Key("trow-out-btn-"+item.ID)).
							Height(20).
							Padding(0, 6).
							Radius(4).
							Background(p.Surface).
							AlignItems(ui.Center).
							Label(lbl + " " + title)
						if btn.Hovered() {
							btn.Background(p.SurfaceHover)
						}
						btn.OnClick(func() {
							ts.ExpandedToolOut[item.ID] = !showOut
						})
						btn.Children(func() {
							ui.Text(c, lbl).FontSize(10.5).TextColor(p.TextSecondary).SingleLine()
						})
					}
				})
			})

			// Touched file chips
			if len(item.TouchedPaths) > 0 {
				ui.Row(c).FillWidth().Wrap().Gap(5).Children(func() {
					for i, tp := range item.TouchedPaths {
						path := tp
						chip := ui.ButtonBase(c.Key(fmt.Sprintf("trow-fp-%s-%d", item.ID, i))).
							Height(20).
							Padding(0, 6).
							Radius(4).
							Background(p.Surface).
							Border(1, p.BorderSubtle).
							AlignItems(ui.Center).
							Gap(4).
							Label("Open " + path)
						if chip.Hovered() {
							chip.Background(p.SurfaceHover)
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
							theme.Icon(c, "doc.text", 10, p.Accent)
							ui.Text(c, path).Font("monospace").FontSize(10.5).TextColor(p.TextSecondary).SingleLine()
						})
					}
				})
			}

			// Expandable live command output tail + "Load full output" button
			if showOut {
				ui.Column(c.Key("trow-out-box-"+item.ID)).
					FillWidth().
					Padding(8).
					Gap(6).
					Radius(5).
					Background(p.CodeBg).
					Border(1, p.BorderSubtle).
					Children(func() {
						displayOut := liveOut
						if displayOut == "" && item.Error != "" {
							displayOut = item.Error
						}
						if displayOut == "" {
							displayOut = "(no preview captured yet)"
						}
						ui.Text(c, displayOut).Font("monospace").FontSize(11).TextColor(p.TextSecondary)

						if item.Error != "" && liveOut != "" {
							ui.Text(c, "Error: "+item.Error).Font("monospace").FontSize(11).TextColor(p.Danger)
						}

						if !ts.LoadedFullOut[item.ID] {
							loadLbl := "Load full output"
							if ts.LoadingFullOut[item.ID] {
								loadLbl = "Loading..."
							}
							ui.Row(c).FillWidth().Justify(ui.End).Children(func() {
								ui.Button(c.Key("trow-loadfull-"+item.ID), loadLbl).
									Height(22).
									FontSize(11).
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

// renderDiffCard renders an inline DiffCard that jumps to the Diffs pane when clicked.
func renderDiffCard(c *ui.Context, st *state.AppState, threadID, key string, paths []string) {
	p := theme.Current(c)
	primary := ""
	if len(paths) > 0 {
		primary = paths[0]
	}
	title := primary
	if len(paths) > 1 {
		title = fmt.Sprintf("%s +%d more", filepath.Base(primary), len(paths)-1)
	}

	card := ui.ButtonBase(c.Key(key)).
		FillWidth().
		Padding(9, 12).
		Radius(theme.ControlRadius + 2).
		Background(p.Surface).
		Border(1, p.Border).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(8).
		Label("Open diff for " + title)
	if card.Hovered() {
		card.Background(p.SurfaceHover).Border(1, p.Accent.Alpha(0.45))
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
			ui.Row(c).Size(24, 24).Center().Radius(6).Background(p.DiffAddBg).Shrink(0).Children(func() {
				theme.Icon(c, "doc.on.doc", 12, p.DiffAdd)
			})
			ui.Column(c).Grow(1).Gap(2).Children(func() {
				ui.Text(c, "Edited "+title).FontSize(12.5).Bold().TextColor(p.Text).SingleLine()
				ui.Text(c, "Click to inspect changes in Diffs pane").FontSize(11).TextColor(p.TextMuted).SingleLine()
			})
		})
		theme.Pill(c, "chevron.right", "View Diff", p.Accent, p.AccentSoft)
	})
}

func renderWaitingMarker(c *ui.Context, key, title, detail string, onCancel func()) {
	p := theme.Current(c)
	ui.Row(c.Key(key)).
		FillWidth().
		Padding(8, 12).
		Radius(theme.ControlRadius + 2).
		Background(p.AccentSoft).
		Border(1, p.Accent.Alpha(0.28)).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(8).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Grow(1).Children(func() {
				theme.Spinner(c, 13, p.Accent)
				ui.Text(c, title).FontSize(12.5).Bold().TextColor(p.Text).SingleLine()
				if detail != "" {
					ui.Text(c, detail).FontSize(11.5).TextColor(p.TextMuted).SingleLine()
				}
			})
			if onCancel != nil {
				ui.Button(c.Key(key+"-cancel"), "Cancel").
					Height(24).
					FontSize(11.5).
					Label("Cancel active run").
					OnClick(onCancel)
			}
		})
}

func renderSummaryCard(c *ui.Context, ts *chatViewState, key, title, detail string) {
	p := theme.Current(c)
	open := ts.ExpandedSummary[key]

	ui.Column(c.Key(key)).
		FillWidth().
		Padding(6, 10).
		Gap(6).
		Radius(theme.ControlRadius).
		Background(p.Surface).
		Border(1, p.BorderSubtle).
		Children(func() {
			row := ui.ButtonBase(c.Key(key+"-toggle")).
				FillWidth().
				AlignItems(ui.Center).
				Justify(ui.SpaceBetween).
				Gap(8).
				Label(title)
			row.OnClick(func() {
				ts.ExpandedSummary[key] = !open
			})
			row.Children(func() {
				ui.Row(c).AlignItems(ui.Center).Gap(6).Children(func() {
					theme.Icon(c, "arrow.down.right.and.arrow.up.left", 11.5, p.Info)
					ui.Text(c, title).FontSize(11.5).Bold().TextColor(p.TextSecondary).SingleLine()
				})
				chev := "chevron.right"
				if open {
					chev = "chevron.down"
				}
				theme.Icon(c, chev, 10, p.TextMuted)
			})
			if open && detail != "" {
				theme.Divider(c)
				ui.Text(c, detail).FontSize(12).TextColor(p.TextMuted)
			}
		})
}

func renderErrorRow(c *ui.Context, st *state.AppState, threadID, key, msgID, detail string) {
	p := theme.Current(c)
	if detail == "" {
		detail = "An unexpected error occurred during this run."
	}
	ui.Row(c.Key(key)).
		FillWidth().
		Padding(10, 12).
		Radius(theme.ControlRadius + 2).
		Background(p.DangerSoft).
		Border(1, p.Danger.Alpha(0.35)).
		AlignItems(ui.Center).
		Justify(ui.SpaceBetween).
		Gap(10).
		Children(func() {
			ui.Row(c).AlignItems(ui.Center).Gap(8).Grow(1).Children(func() {
				theme.Icon(c, "exclamationmark.triangle", 14, p.Danger)
				ui.Text(c, detail).FontSize(12.5).TextColor(p.Danger)
			})
			if msgID != "" {
				ui.Button(c.Key(key+"-retry"), "Retry").
					Height(24).
					FontSize(11.5).
					OnClick(func() {
						retryMessage(st, threadID, msgID)
					})
			}
		})
}

// renderChatMinimap renders Capy's right-edge jump rail for quick navigation
// across turns, tool clusters, diffs, and errors.
func renderChatMinimap(c *ui.Context, ts *chatViewState, threadID string, entries []timelineEntry) {
	p := theme.Current(c)
	visFirst, visLast := ts.ListState.Visible()

	ui.Column(c.Key("chat-minimap-"+threadID)).
		Width(16).
		FillHeight().
		Padding(10, 3).
		Gap(3).
		AlignItems(ui.Center).
		Background(p.Panel).
		Shrink(0).
		Children(func() {
			for i, e := range entries {
				idx := i
				inView := idx >= visFirst && idx <= visLast
				var col ui.Color
				var w float32 = 8
				switch e.Kind {
				case entryUserMessage:
					col = p.Accent
					w = 10
				case entryActivityCluster:
					col = p.Warning
					w = 7
				case entryDiffCard:
					col = p.Success
					w = 9
				case entryErrorRow:
					col = p.Danger
					w = 10
				default:
					col = p.TextFaint
					w = 8
				}
				if !inView {
					col = col.Alpha(0.42)
				}
				tick := ui.ButtonBase(c.Key(fmt.Sprintf("mm-%s-%d", threadID, idx))).
					Size(w, 4).
					Radius(2).
					Background(col).
					Label(fmt.Sprintf("Jump to item %d", idx+1))
				if tick.Hovered() {
					tick.Background(p.Accent)
				}
				tick.OnClick(func() {
					ts.ListState.FollowEnd = false
					ts.ListState.ScrollTo(idx, ui.Start)
				})
			}
		})
}

func sendThreadMessage(st *state.AppState, cs *composerState, threadID, text string, isRunning bool) {
	if st == nil || threadID == "" {
		return
	}
	now := time.Now()
	attIDs := make([]string, 0, len(cs.Attachments))
	var atts []protocol.Attachment
	for _, a := range cs.Attachments {
		attIDs = append(attIDs, a.ID)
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
	if isRunning {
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
		if th, ok := st.FindThread(threadID); ok {
			th.Status = protocol.ThreadStatusWorking
			th.UpdatedAt = now
		}
	}

	params := protocol.MessageSendParams{
		ThreadID:       threadID,
		Text:           text,
		AttachmentIDs:  attIDs,
		Delivery:       delivery,
		ProviderID:     cs.ProviderID,
		ModelID:        cs.ModelID,
		Effort:         cs.Effort,
		PermissionMode: cs.PermissionMode,
	}
	runBackend(st, func(ctx context.Context) error {
		_, err := st.Backend.SendMessage(ctx, params)
		return err
	}, nil)
}

func formatDurationMs(ms int64) string {
	if ms < 1000 {
		return fmt.Sprintf("%dms", ms)
	}
	return fmt.Sprintf("%.1fs", float64(ms)/1000.0)
}
