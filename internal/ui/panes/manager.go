// Package panes implements Nova's workspace thread panes rendered inside
// tile.Surface: Overview, Files tree, File/Drive/Attachment viewer & editor,
// Turn-by-turn Diffs, Ghostty VT Shell, Browser & Service Preview, Setup,
// Task/SideThread, and inline PR/Issue/CaptainIssues viewers.
//
// Strictly zero transient MyGo ui.* build values are stored in this package.
package panes

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/terminal"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/editor"
	"github.com/google/uuid"

	"glitched-nova/internal/browse"
	"glitched-nova/internal/browsertool"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/markdown"
	"glitched-nova/internal/ui/mermaid"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/tile"
	"glitched-nova/internal/ui/visuals"
)

// TerminalOpener opens or attaches to a daemon-backed PTY connection suitable
// for MyGo's plugins/terminal.Options{Conn: conn}. It returns the stream, the
// resolved daemon session ID, and any error.
type TerminalOpener func(ctx context.Context, workspaceRoot, existingSessionID string) (io.ReadWriteCloser, string, error)

// Manager owns all persistent, non-transient widget state across open thread
// panes (editors, diffs, file outlines, Ghostty terminals, web views, scroll
// positions, and cached RPC payloads), and cleans up resources on pane close.
type Manager struct {
	mu sync.Mutex

	// Optional runtime hooks wired by cmd/nova or tests.
	TerminalOpener       TerminalOpener
	OnSendReviewComment  func(threadID, comment string)
	OnOpenExternalEditor func(path string)
	browserOpener        browse.Opener
	visualPreviewFn      func(ctx context.Context, req browsertool.VisualPreviewRequest) (*browsertool.VisualPreviewResult, error)

	// Shared markdown rendering options (non-transient), and the state and
	// visual runtime their Mermaid hooks were made for (ensureMarkdownOpts).
	mdOpts    markdown.Options
	mdState   *state.AppState
	mdRuntime *visuals.Runtime

	// Per-pane persistent state maps keyed by paneKey(threadID, tab.ID).
	scrolls   map[string]*ui.ScrollState
	overviews map[string]*overviewPaneState
	fileTrees map[string]*filesPaneState
	files     map[string]*filePaneState
	diffs     map[string]*diffsPaneState
	shells    map[string]*shellPaneState
	browsers  map[string]*browserTab
	previews  map[string]*servicePreviewState
	setups    map[string]*setupPaneState
	auxPanes  map[string]*auxPaneState

	// Ordered browser tabs registry for multi-tab navigation & AgentBrowser.
	nextBrowserTabID int
	browserOrder     []*browserTab
	activeBrowserID  int
	// lastFloatSeq is the newest browserTab.floatSeq (raiseFloat).
	lastFloatSeq uint64
	// keeper holds browser pages past their pane tabs: the agent browser's
	// leases. Nil keeps none.
	keeper pageKeeper
	// archived is whether each thread with browser tabs was archived as of
	// the last frame (RenderBrowserHost). On the view's thread.
	archived map[string]bool
	// floatGeoms is where the user put each thread's floating browser
	// (floatGeom). On the view's thread.
	floatGeoms map[string]*floatGeom
	// zooms is each page's zoom other than 1, by tab id (zoomPage). On the
	// view's thread.
	zooms map[int]float64
	// floatRev is the revision of what floats (bumpFloat); composers is
	// each thread's chat composer box (FloatingBrowserInChat). Made as
	// needed, under mu.
	floatRev  *ui.Signal[uint64]
	composers map[string]*ui.Signal[ui.Rect]

	// Thread-safe queue and active UI context tracking for marshaling background
	// updates onto the UI goroutine when st.Window() == nil (e.g. ui.NewTester).
	pendingMu sync.Mutex
	pending   []func()
	uiCtxs    map[*ui.Context]int
}

// NewManager constructs an empty Manager ready to render panes inside tile.Surface.
func NewManager() *Manager {
	m := &Manager{
		scrolls:   make(map[string]*ui.ScrollState),
		overviews: make(map[string]*overviewPaneState),
		fileTrees: make(map[string]*filesPaneState),
		files:     make(map[string]*filePaneState),
		diffs:     make(map[string]*diffsPaneState),
		shells:    make(map[string]*shellPaneState),
		browsers:  make(map[string]*browserTab),
		previews:  make(map[string]*servicePreviewState),
		setups:    make(map[string]*setupPaneState),
		auxPanes:  make(map[string]*auxPaneState),
		uiCtxs:    make(map[*ui.Context]int),
	}
	m.mdOpts.Code = mermaid.CodeHooks(mermaid.Options{PaletteFunc: theme.Current})
	return m
}

// ensureMarkdownOpts binds mdOpts' Mermaid hooks to st's theme and
// lightbox, again whenever st or its visual runtime changes.
func (m *Manager) ensureMarkdownOpts(st *state.AppState) {
	if st == nil || (m.mdState == st && m.mdRuntime == st.VisualRuntime) {
		return
	}
	m.mdState, m.mdRuntime = st, st.VisualRuntime
	m.mdOpts.Code = mermaid.CodeHooks(mermaid.Options{PaletteFunc: st.ThemePalette, OnExpand: st.VisualRuntime.SVGLightbox()})
}

// SetBrowserOpener configures the browse.Opener used by PaneBrowser tabs
// (for example sysweb.Opener(win) in the desktop app, or a fake opener in tests).
// When nil, PaneBrowser renders a clean headless placeholder.
func (m *Manager) SetBrowserOpener(opener browse.Opener) {
	m.mu.Lock()
	m.browserOpener = opener
	m.mu.Unlock()
}

func (m *Manager) getBrowserOpener() browse.Opener {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.browserOpener
}

// SetVisualPreviewHandler wires the offscreen HTML visual preview capture
// handler invoked when AgentBrowser receives browsertool.InternalVisualPreviewTool.
func (m *Manager) SetVisualPreviewHandler(fn func(ctx context.Context, req browsertool.VisualPreviewRequest) (*browsertool.VisualPreviewResult, error)) {
	m.mu.Lock()
	m.visualPreviewFn = fn
	m.mu.Unlock()
}

func (m *Manager) getVisualPreviewHandler() func(ctx context.Context, req browsertool.VisualPreviewRequest) (*browsertool.VisualPreviewResult, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.visualPreviewFn
}

// AgentBrowser returns a browsermcp controller driving this Manager's
// PaneBrowser tabs inside st on the UI thread.
func (m *Manager) AgentBrowser(st *state.AppState) *AgentBrowser {
	return NewAgentBrowser(m, st, nil)
}

func paneKey(threadID, tabID string) string {
	return threadID + ":" + tabID
}

func (m *Manager) scrollFor(key string) *ui.ScrollState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s, ok := m.scrolls[key]; ok {
		return s
	}
	s := ui.NewScrollState()
	m.scrolls[key] = s
	return s
}

// pageKeeper holds browser pages past their pane tabs. Its methods but
// keeps run on the view's thread.
type pageKeeper interface {
	// keeps reports whether a lease holds tab id's page.
	keeps(id int) bool
	// threadTab is the tab threadID used last of those it leases, or nil.
	threadTab(threadID string) *browserTab
	// detached hears that a kept page lost its pane tab.
	detached()
	// closed hears that tab id is gone for good.
	closed(id int)
	// release ends threadID's leases.
	release(threadID string)
}

func (m *Manager) setKeeper(k pageKeeper) {
	m.mu.Lock()
	m.keeper = k
	m.mu.Unlock()
}

func (m *Manager) getKeeper() pageKeeper {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.keeper
}

// ClosePane releases all persistent state and native resources (terminals,
// webviews) held for a closed pane tab. A browser page an agent leases is
// detached instead, and lives on until the lease ends.
func (m *Manager) ClosePane(threadID, tabID string) {
	key := paneKey(threadID, tabID)
	m.dropKey(key, false)
}

// closeKey releases key's pane state, destroying its browser page.
func (m *Manager) closeKey(key string) {
	m.dropKey(key, true)
}

// dropKey releases key's pane state. Unless force, a browser page the
// keeper keeps is detached from its pane tab rather than destroyed.
func (m *Manager) dropKey(key string, force bool) {
	m.mu.Lock()
	br := m.browsers[key]
	keeper := m.keeper
	m.mu.Unlock()
	keep := br != nil && !force && (br.userFloat || keeper != nil && keeper.keeps(br.id))

	m.mu.Lock()
	sh := m.shells[key]
	pr := m.previews[key]
	delete(m.scrolls, key)
	delete(m.overviews, key)
	delete(m.fileTrees, key)
	delete(m.files, key)
	delete(m.diffs, key)
	delete(m.shells, key)
	if br != nil && !keep {
		delete(m.browsers, key)
		for i, t := range m.browserOrder {
			if t == br {
				m.browserOrder = append(m.browserOrder[:i], m.browserOrder[i+1:]...)
				break
			}
		}
		if m.activeBrowserID == br.id {
			if len(m.browserOrder) > 0 {
				m.activeBrowserID = m.browserOrder[len(m.browserOrder)-1].id
			} else {
				m.activeBrowserID = 0
			}
		}
	}
	delete(m.previews, key)
	delete(m.setups, key)
	delete(m.auxPanes, key)
	m.mu.Unlock()

	if sh != nil {
		sh.closeTerminal()
	}
	changed := false
	switch {
	case keep:
		br.stopAnnotating(true)
		if !br.detached {
			br.detached, changed = true, true
			if keeper != nil {
				keeper.detached()
			}
		}
	case br != nil:
		changed = true
		delete(m.zooms, br.id)
		br.closePage()
		if keeper != nil {
			keeper.closed(br.id)
		}
	}
	if pr != nil {
		pr.closed = true
		pr.releaseVisual()
		if pr.webView != nil && !pr.webView.IsDestroyed() {
			pr.webView.Destroy()
			pr.webView = nil
		}
		pr.dropCarried()
	}
	if changed {
		m.bumpFloat()
	}
}

// PruneThread releases state for any pane belonging to threadID that is no
// longer present in layout. A hidden side panel's panes are still present.
func (m *Manager) PruneThread(threadID string, layout *state.ThreadLayout) {
	active := make(map[string]bool)
	if layout != nil && layout.Root != nil {
		collectLayoutTabKeys(threadID, layout.Root, active)
		collectLayoutTabKeys(threadID, layout.HiddenSide, active)
	}
	prefix := threadID + ":"

	m.mu.Lock()
	var stale []string
	collectStale := func(k string) {
		if strings.HasPrefix(k, prefix) && !active[k] {
			stale = append(stale, k)
		}
	}
	for k := range m.scrolls {
		collectStale(k)
	}
	for k := range m.overviews {
		collectStale(k)
	}
	for k := range m.fileTrees {
		collectStale(k)
	}
	for k := range m.files {
		collectStale(k)
	}
	for k := range m.diffs {
		collectStale(k)
	}
	for k := range m.shells {
		collectStale(k)
	}
	for k := range m.browsers {
		collectStale(k)
	}
	for k := range m.previews {
		collectStale(k)
	}
	for k := range m.setups {
		collectStale(k)
	}
	for k := range m.auxPanes {
		collectStale(k)
	}
	m.mu.Unlock()

	seen := make(map[string]bool, len(stale))
	for _, k := range stale {
		if !seen[k] {
			seen[k] = true
			m.dropKey(k, false)
		}
	}
}

func collectLayoutTabKeys(threadID string, node *state.TileNode, out map[string]bool) {
	if node == nil {
		return
	}
	if node.IsSplit {
		collectLayoutTabKeys(threadID, node.First, out)
		collectLayoutTabKeys(threadID, node.Second, out)
		return
	}
	for _, tab := range node.Tabs {
		out[paneKey(threadID, tab.ID)] = true
	}
}

// Close releases every terminal, webview, and cached pane state held by Manager.
func (m *Manager) Close() {
	m.mu.Lock()
	keys := make([]string, 0, len(m.shells)+len(m.browsers)+len(m.previews)+len(m.scrolls))
	seen := make(map[string]bool)
	add := func(k string) {
		if !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	for k := range m.scrolls {
		add(k)
	}
	for k := range m.overviews {
		add(k)
	}
	for k := range m.fileTrees {
		add(k)
	}
	for k := range m.files {
		add(k)
	}
	for k := range m.diffs {
		add(k)
	}
	for k := range m.shells {
		add(k)
	}
	for k := range m.browsers {
		add(k)
	}
	for k := range m.previews {
		add(k)
	}
	for k := range m.setups {
		add(k)
	}
	for k := range m.auxPanes {
		add(k)
	}
	m.mu.Unlock()

	for _, k := range keys {
		m.closeKey(k)
	}
}

// RendererForThread returns a tile.PaneRenderer adapter bound to st and threadID.
// When chatRenderer is non-nil, state.PaneChat tabs are delegated to it.
func (m *Manager) RendererForThread(st *state.AppState, threadID string, chatRenderer tile.PaneRenderer) tile.PaneRenderer {
	return func(tab state.PaneTab, leafID string, active bool) ui.Element {
		if tab.Kind == state.PaneChat && chatRenderer != nil {
			return chatRenderer(tab, leafID, active)
		}
		return m.RenderPane(st, threadID, tab, leafID, active)
	}
}

// activePaneMemo follows whether leafID is threadID's active pane. A thread
// with no layout (a pane rendered on its own) keeps active as given.
func activePaneMemo(st *state.AppState, threadID, leafID string, active bool) *ui.Memo[bool] {
	return ui.NewMemo(func() bool {
		if st == nil || threadID == "" || leafID == "" {
			return active
		}
		_ = st.Track(state.DomainTiles)
		if l, ok := st.Layouts[threadID]; ok && l != nil {
			return l.ActivePaneID == leafID
		}
		return active
	})
}

// postUI marshals background goroutine state updates onto the UI thread via
// st.Dispatch (win.Update) when a live MyGo window is attached, else posts
// them to the mounted view (registerUICtx), or queues them until a view
// mounts (mountUI) and takes them.
func (m *Manager) postUI(st *state.AppState, fn func()) {
	m.postUICtx(nil, st, fn)
}

func (m *Manager) registerUICtx(c *ui.Context) {
	if c == nil {
		return
	}
	m.pendingMu.Lock()
	if m.uiCtxs == nil {
		m.uiCtxs = make(map[*ui.Context]int)
	}
	m.uiCtxs[c]++
	m.pendingMu.Unlock()
	ui.OnCleanup(func() {
		m.pendingMu.Lock()
		if n := m.uiCtxs[c]; n <= 1 {
			delete(m.uiCtxs, c)
		} else {
			m.uiCtxs[c] = n - 1
		}
		m.pendingMu.Unlock()
	})
}

// runCall runs what the desktop shares with the phone, and posts its end as
// postUICtx does.
func (m *Manager) runCall(c *ui.Context, st *state.AppState) state.RunCall {
	return func(timeout time.Duration, work func(ctx context.Context) error, done func(err error)) {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), timeout)
			defer cancel()
			err := work(ctx)
			m.postUICtx(c, st, func() { done(err) })
		}()
	}
}

// postUICtx marshals background updates onto the UI thread via st.Dispatch when
// a live MyGo window is attached, else c.Post (works in both live windows and
// ui.Tester), falling back to drainPending when no UI context is mounted.
func (m *Manager) postUICtx(c *ui.Context, st *state.AppState, fn func()) {
	if fn == nil {
		return
	}
	if st != nil && st.Window() != nil {
		st.Dispatch(fn)
		return
	}
	if c == nil {
		m.pendingMu.Lock()
		for ctx := range m.uiCtxs {
			c = ctx
			break
		}
		m.pendingMu.Unlock()
	}
	if c != nil {
		c.Post(func() {
			fn()
			if st != nil {
				st.Notify()
			}
		})
		return
	}
	m.pendingMu.Lock()
	m.pending = append(m.pending, fn)
	m.pendingMu.Unlock()
}

func (m *Manager) drainPending() {
	m.pendingMu.Lock()
	if len(m.pending) == 0 {
		m.pendingMu.Unlock()
		return
	}
	batch := m.pending
	m.pending = nil
	m.pendingMu.Unlock()
	for _, fn := range batch {
		fn()
	}
}

// RenderPane dispatches a thread workspace PaneTab to its native MyGo pane renderer.
func (m *Manager) RenderPane(st *state.AppState, threadID string, tab state.PaneTab, leafID string, active bool) ui.Element {
	if st == nil {
		st = state.NewAppState(nil)
	}
	m.mountUI()
	switch tab.Kind {
	case state.PaneOverview:
		return m.renderOverview(st, threadID, tab, leafID, active)
	case state.PaneFiles:
		return m.renderFiles(st, threadID, tab, leafID, active)
	case state.PaneFile, state.PaneDriveFile, state.PaneAttachment:
		return m.renderFile(st, threadID, tab, leafID, active)
	case state.PaneDiffs:
		return m.renderDiffs(st, threadID, tab, leafID, active)
	case state.PaneShell:
		return m.renderShell(st, threadID, tab, leafID, active)
	case state.PaneBrowser:
		return m.renderBrowser(st, threadID, tab, leafID, active)
	case state.PaneServicePreview:
		return m.renderServicePreview(st, threadID, tab, leafID, active)
	case state.PaneSetup:
		return m.renderSetup(st, threadID, tab, leafID, active)
	case state.PaneTask:
		return m.renderTask(st, threadID, tab, leafID, active)
	case state.PaneSideThread:
		return m.renderSideThread(st, threadID, tab, leafID, active)
	case state.PanePR:
		return m.renderPR(st, threadID, tab, leafID, active)
	case state.PaneIssue:
		return m.renderIssue(st, threadID, tab, leafID, active)
	case state.PaneCaptainIssues:
		return m.renderCaptainIssues(st, threadID, tab, leafID, active)
	case state.PaneChat:
		return theme.EmptyState("bubble.left.and.bubble.right", "Chat", "Route chat tabs to thread.ChatView in cmd/nova.", nil)
	default:
		label, icon := state.PaneKindMeta(tab.Kind)
		return theme.EmptyState(icon, label, "Unsupported pane kind: "+string(tab.Kind), nil)
	}
}

// resolveThreadHostID resolves the target HostID for threadID by checking the
// thread's HostID first, then its associated project's HostID, else "".
func resolveThreadHostID(st *state.AppState, threadID string) string {
	if st == nil || threadID == "" {
		return ""
	}
	if th, ok := st.KnownThread(threadID); ok && th != nil {
		if hid := strings.TrimSpace(th.HostID); hid != "" {
			return hid
		}
		if proj := projectForThread(st, threadID); proj != nil {
			if hid := strings.TrimSpace(proj.HostID); hid != "" {
				return hid
			}
		}
	}
	return ""
}

// workspaceRootForThread resolves the active worktree or project root path for threadID.
func workspaceRootForThread(st *state.AppState, threadID string) string {
	if th, ok := st.KnownThread(threadID); ok && th != nil {
		if strings.TrimSpace(th.WorktreePath) != "" {
			return th.WorktreePath
		}
		if th.ProjectID != "" {
			for _, pr := range st.Projects {
				if pr.ID == th.ProjectID && pr.RootPath != "" {
					return pr.RootPath
				}
			}
		}
	}
	// Never another project's folder: what is written, committed or deleted
	// there would be someone else's.
	return ""
}

// projectForThread returns the Project associated with threadID, if any.
func projectForThread(st *state.AppState, threadID string) *protocol.Project {
	if th, ok := st.KnownThread(threadID); ok && th != nil && th.ProjectID != "" {
		for i := range st.Projects {
			if st.Projects[i].ID == th.ProjectID {
				return &st.Projects[i]
			}
		}
	}
	return nil
}

// OpenFileTab opens a workspace file (optionally jumping to a 1-based line
// number) inside a PaneFile tab for threadID.
func (m *Manager) OpenFileTab(st *state.AppState, threadID, leafID, relPath string, line int) string {
	return m.openFileTab(st, threadID, leafID, relPath, line)
}

// openFileTab opens a workspace file (optionally with a 1-based line number) in a PaneFile tab.
func (m *Manager) openFileTab(st *state.AppState, threadID, leafID, relPath string, line int) string {
	clean := filepath.ToSlash(strings.TrimSpace(relPath))
	if clean == "" {
		return ""
	}
	title := filepath.Base(clean)
	tabID := st.OpenPaneTab(threadID, leafID, state.PaneTab{
		Kind:     state.PaneFile,
		Title:    title,
		Icon:     fileIconName(clean, false),
		Path:     clean,
		Closable: true,
	})
	if line > 0 {
		key := paneKey(threadID, tabID)
		fs := m.fileStateFor(key)
		fs.pendingLine = line
		if fs.editorState != nil && fs.loaded.Peek() {
			fs.editorState.GoTo(editor.Pos{Line: max(0, line-1), Col: 0})
			fs.pendingLine = 0
		}
	}
	return tabID
}

// reviewCommentSendTimeout bounds a review comment's SendMessage call.
const reviewCommentSendTimeout = 15 * time.Second

// sendMessage is SendToThread, unless OnSendReviewComment takes the message.
func (m *Manager) sendMessage(st *state.AppState, threadID string, msg state.UnsentMessage, giveBack, sent, done func()) {
	comment := strings.TrimSpace(msg.Text)
	if m.OnSendReviewComment != nil && (comment != "" || len(msg.Attachments) > 0) {
		m.OnSendReviewComment(threadID, comment)
		if sent != nil {
			sent()
		}
		if done != nil {
			done()
		}
		return
	}
	SendToThread(st, m.runCall(nil, st), threadID, msg, giveBack, sent, done)
}

// sender returns sendMessage for one thread.
func (m *Manager) sender(st *state.AppState, threadID string) Sender {
	return func(msg state.UnsentMessage, giveBack, sent, done func()) {
		m.sendMessage(st, threadID, msg, giveBack, sent, done)
	}
}

// SendToThread sends a diff review or a message to a thread. One
// sent before has its command ID. giveBack puts the words back where they were
// written if the hub doesn't take them; without it they wait with the thread's
// unsent messages. sent, if not nil, says that they arrived in place of the
// usual notice. done, if not nil, runs once the hub has answered or failed to,
// unless the user has changed hubs.
func SendToThread(st *state.AppState, run state.RunCall, threadID string, msg state.UnsentMessage, giveBack, sent, done func()) {
	comment := strings.TrimSpace(msg.Text)
	if comment == "" && len(msg.Attachments) == 0 {
		return
	}
	if st.Backend != nil {
		backend := st.PinHub()
		delivery := st.Preferences.MessageDelivery()
		epoch, hubID := st.HubEpoch(), st.ActiveHub.ID
		timeout := st.MessageTimeout(threadID, reviewCommentSendTimeout)
		commandID := cmp.Or(msg.CommandID, uuid.NewString())
		var res protocol.MessageSendResult
		run(timeout, func(ctx context.Context) (err error) {
			res, err = backend.SendMessage(ctx, protocol.MessageSendParams{
				CommandID:     commandID,
				ThreadID:      threadID,
				Text:          comment,
				AttachmentIDs: msg.AttachmentIDs(),
				Delivery:      delivery,
			})
			return err
		}, func(err error) {
			if epoch != st.HubEpoch() {
				if err != nil && giveBack != nil {
					giveBack()
				} else if err != nil {
					st.SaveUnsentMessage(threadID, state.UnsentMessage{
						CommandID: commandID, Text: comment, Attachments: msg.Attachments, HubID: hubID,
						MayHaveArrived: msg.MayHaveArrived || state.SendMayHaveArrived(err),
					})
				}
				return
			}
			if done != nil {
				defer done()
			}
			switch {
			case err != nil:
				if giveBack == nil || st.ThreadBoatStatus(threadID).Label != "" {
					st.SaveUnsentMessage(threadID, state.UnsentMessage{
						CommandID: commandID, Text: comment, Attachments: msg.Attachments, HubID: hubID,
						MayHaveArrived: msg.MayHaveArrived || state.SendMayHaveArrived(err),
					})
				} else {
					giveBack()
				}
				st.PushToast(state.ToastError, "Comment failed", err.Error())
			case res.Queued != nil:
				st.PushToast(state.ToastSuccess, "Review comment queued", "Sends when the agent is free and its machine is awake.")
			case sent != nil:
				sent()
			default:
				st.PushToast(state.ToastSuccess, "Review comment sent", "Posted to thread.")
			}
		})
	} else {
		st.PushToast(state.ToastInfo, "Review comment queued", comment)
		if done != nil {
			done()
		}
	}
}

// paneToolbar renders a pane's 40px toolbar on the pane surface.
func paneToolbar(key string, children func()) ui.Element {
	return ui.Row().Key(key).
		Style(style.Width(style.Fill), style.MinHeight(40), style.Padding(theme.Space6, theme.Space8), style.Align(style.Center), style.Gap(theme.Space4), style.NoShrink(true)).
		Children(children)
}

// compactButton renders a compact ghost button with an icon and a label.
// Active marks a toggle that is on.
func compactButton(key, iconName, label string, active bool) ui.Element {
	return paneButton(key, theme.ButtonGhost, iconName, label, active)
}

// paneButton renders a compact button of the given variant.
func paneButton(key any, variant theme.ButtonVariant, iconName, label string, active bool) ui.Element {
	return theme.Button(key, theme.ButtonSpec{Variant: variant, Size: theme.SizeCompact, Icon: iconName, Label: label, Active: active})
}

// paneIconButton renders a compact square ghost button whose tooltip is its
// accessible name.
func paneIconButton(key any, iconName, tooltip string, active bool) ui.Element {
	return theme.Button(key, theme.ButtonSpec{Variant: theme.ButtonGhost, Size: theme.SizeCompact, Icon: iconName, Tooltip: tooltip, Active: active})
}

// Ensure compile-time reference to mygo.WebView and terminal.Terminal in manager.go.
var (
	_ *mygo.WebView
	_ *terminal.Terminal
)

// dynLabel renders a reactive text element in ts whose color tracks theme.Current().
func dynLabel[V ui.StringValue](ts theme.TextStyle, v V, colorFn func(theme.Palette) style.Color) ui.Element {
	return ui.Text(v).Style(ts.StyleAttr(), style.TextColor(func() style.Color {
		return colorFn(theme.Current())
	}))
}

func panelBg() style.Attr {
	return style.Background(func() style.Color { return theme.Current().Panel })
}

func dangerSoftBg() style.Attr {
	return style.Background(func() style.Color { return theme.Current().DangerSoft })
}

func dangerTextColor(p theme.Palette) style.Color { return p.DangerInk }

func paneErrorBanner[V ui.StringValue](msg V) ui.Element {
	return ui.Row().Style(style.Width(style.Fill), style.Padding(theme.Space6, theme.Space12), dangerSoftBg()).Children(func() {
		dynLabel(theme.Small, msg, dangerTextColor)
	})
}

// diffStat renders "+n −n" in tabular figures, leaving out a zero side.
func diffStat(additions, deletions int) ui.Element {
	return ui.Row().Style(style.Align(style.Center), style.Gap(theme.Space4), style.NoShrink(true)).Children(func() {
		if additions > 0 {
			theme.Tabular(dynLabel(theme.Readout, fmt.Sprintf("+%d", additions), func(p theme.Palette) style.Color { return p.DiffAdd })).Style(style.SingleLine(true))
		}
		if deletions > 0 {
			theme.Tabular(dynLabel(theme.Readout, fmt.Sprintf("−%d", deletions), func(p theme.Palette) style.Color { return p.DiffDel })).Style(style.SingleLine(true))
		}
	})
}

// paneFileHeader renders the 36px header over a file or a diff: file icon,
// name, directory, then trailing chips and actions, over a hairline.
func paneFileHeader(key, path string, trailing func()) {
	ui.Row().Key(key).
		Style(style.Width(style.Fill), style.Height(36), style.Padding(0, theme.Space6, 0, theme.Space12), style.Align(style.Center), style.Gap(theme.Space8), style.NoShrink(true)).
		Children(func() {
			theme.Icon(fileIconName(path, false), theme.IconControl, style.Palette.TextMuted)
			ui.Row().Style(style.Grow(1), style.Shrink(1), style.Align(style.Baseline), style.Gap(theme.Space6)).Label(path).Children(func() {
				theme.Label(theme.BodyStrong, filepath.Base(path), style.Color{}).Style(style.SingleLine(true), style.NoShrink(true))
				if dir := filepath.Dir(path); dir != "." && dir != "" && dir != "/" {
					theme.Label(theme.Small, dir, style.Color{}).Style(style.SingleLine(true), style.Shrink(1))
				}
			})
			if trailing != nil {
				trailing()
			}
		})
	theme.Divider()
}
