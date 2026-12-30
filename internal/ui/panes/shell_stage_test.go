package panes_test

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/panes"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/terminals"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

const sendToTerminalLabel = "Send to terminal"

type fakePTYConn struct {
	mu      sync.Mutex
	cond    *sync.Cond
	chunks  [][]byte
	eof     bool
	closed  bool
	broken  bool // the link ended, and not the shell
	written []byte
	resizes [][2]int
}

func newFakePTYConn() *fakePTYConn {
	f := &fakePTYConn{}
	f.cond = sync.NewCond(&f.mu)
	return f
}

func (f *fakePTYConn) Emit(s string) {
	f.mu.Lock()
	if !f.eof && !f.closed {
		f.chunks = append(f.chunks, []byte(s))
		f.cond.Broadcast()
	}
	f.mu.Unlock()
}

func (f *fakePTYConn) Exit() {
	f.mu.Lock()
	f.eof = true
	f.cond.Broadcast()
	f.mu.Unlock()
}

func (f *fakePTYConn) Break() {
	f.mu.Lock()
	f.broken = true
	f.mu.Unlock()
	f.Exit()
}

func (f *fakePTYConn) ExitCode() (int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return 0, f.eof && !f.broken
}

func (f *fakePTYConn) Read(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for len(f.chunks) == 0 && !f.eof && !f.closed {
		f.cond.Wait()
	}
	if len(f.chunks) > 0 {
		chunk := f.chunks[0]
		n := copy(p, chunk)
		if n < len(chunk) {
			f.chunks[0] = chunk[n:]
		} else {
			f.chunks = f.chunks[1:]
		}
		return n, nil
	}
	return 0, io.EOF
}

func (f *fakePTYConn) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.closed {
		return 0, io.ErrClosedPipe
	}
	f.written = append(f.written, p...)
	return len(p), nil
}

func (f *fakePTYConn) Close() error {
	f.mu.Lock()
	f.closed = true
	f.cond.Broadcast()
	f.mu.Unlock()
	return nil
}

func (f *fakePTYConn) Resize(cols, rows int) error {
	f.mu.Lock()
	f.resizes = append(f.resizes, [2]int{cols, rows})
	f.mu.Unlock()
	return nil
}

func (f *fakePTYConn) Written() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return string(f.written)
}

func (f *fakePTYConn) ResetWritten() {
	f.mu.Lock()
	f.written = nil
	f.mu.Unlock()
}

func (f *fakePTYConn) ResizeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.resizes)
}

type ptyOpenRecord struct {
	place             terminals.Place
	workspaceRoot     string
	existingSessionID string
	sessionID         string
	conn              *fakePTYConn
}

type fakePTYRecorder struct {
	mu      sync.Mutex
	records []ptyOpenRecord
	onOpen  func(idx int, conn *fakePTYConn)
}

func (r *fakePTYRecorder) opener() panes.TerminalOpener {
	return func(_ context.Context, existingSessionID string, p terminals.Place) (io.ReadWriteCloser, string, error) {
		conn := newFakePTYConn()
		r.mu.Lock()
		idx := len(r.records)
		sid := fmt.Sprintf("sess-%d", idx+1)
		r.records = append(r.records, ptyOpenRecord{
			workspaceRoot:     p.Root,
			place:             p,
			existingSessionID: existingSessionID,
			sessionID:         sid,
			conn:              conn,
		})
		cb := r.onOpen
		r.mu.Unlock()
		if cb != nil {
			cb(idx, conn)
		}
		return conn, sid, nil
	}
}

func (r *fakePTYRecorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.records)
}

func (r *fakePTYRecorder) get(idx int) ptyOpenRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.records[idx]
}

func playButtonCenters(tt *ui.Tester) []ui.Point {
	var out []ui.Point
	for _, n := range tt.AccessAll() {
		if n.Name != sendToTerminalLabel {
			continue
		}
		out = append(out, ui.Point{
			X: n.Bounds.X + n.Bounds.W/2,
			Y: n.Bounds.Y + n.Bounds.H/2,
		})
	}
	return out
}

func countShellTabs(st *state.AppState, tid string) int {
	layout := st.LayoutForThread(tid)
	count := 0
	var walk func(n *state.TileNode)
	walk = func(n *state.TileNode) {
		if n == nil {
			return
		}
		if n.IsSplit {
			walk(n.First)
			walk(n.Second)
			return
		}
		for _, tab := range n.Tabs {
			if tab.Kind == state.PaneShell {
				count++
			}
		}
	}
	walk(layout.Root)
	return count
}

func newWorkspaceStageTest(
	t *testing.T,
	tid, worktreePath, agentMarkdown string,
	onOpen func(idx int, conn *fakePTYConn),
) (*state.AppState, *panes.Manager, *fakePTYRecorder, *ui.Tester) {
	t.Helper()
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{
		ID:           tid,
		Title:        "Stage Test",
		WorktreePath: worktreePath,
		Status:       protocol.ThreadStatusIdle,
	})
	st.ActiveMessages[tid] = []protocol.Message{
		{
			ID:       "m-agent-" + tid,
			ThreadID: tid,
			Role:     protocol.RoleAssistant,
			Status:   "complete",
			Text:     agentMarkdown,
		},
	}

	rec := &fakePTYRecorder{onOpen: onOpen}
	mgr := panes.NewManager()
	mgr.TerminalOpener = rec.opener()
	t.Cleanup(mgr.Close)

	tt := ui.NewTester(func() {
		theme.ApplyTheme(false, style.Color{})
		thread.ThreadWorkspaceView(st, tid, mgr.RendererForThread(st, tid, nil))
	}, 1280, 820)
	t.Cleanup(tt.Close)
	tt.Frame()
	return st, mgr, rec, tt
}

func TestShellStageSingleLineBracketedPasteAndFocus(t *testing.T) {
	const (
		tid      = "thr-stage-single"
		worktree = "/tmp/nova-worktree-single"
	)
	st, _, rec, tt := newWorkspaceStageTest(t, tid, worktree,
		"Check status:\n\n```bash\ngit status -sb\n```\n",
		nil,
	)

	buttons := playButtonCenters(tt)
	if len(buttons) != 1 {
		t.Fatalf("expected 1 play button, got %d", len(buttons))
	}
	tt.ClickAt(buttons[0])

	waitUntil(t, tt, "PTY open", func() bool {
		return rec.count() == 1
	})
	opened := rec.get(0)
	if opened.workspaceRoot != worktree {
		t.Fatalf("TerminalOpener workspaceRoot = %q, want %q", opened.workspaceRoot, worktree)
	}
	if countShellTabs(st, tid) != 1 {
		t.Fatalf("expected 1 Shell tab, got %d", countShellTabs(st, tid))
	}

	opened.conn.Emit("$ \x1b[?2004h")

	want := "\x1b[200~git status -sb\x1b[201~"
	waitUntil(t, tt, "bracketed paste delivery and focus", func() bool {
		return opened.conn.Written() == want && tt.Focused("Terminal")
	})

	got := opened.conn.Written()
	if strings.HasSuffix(got, "\r") || strings.HasSuffix(got, "\n") || strings.ContainsAny(got, "\r\n") {
		t.Fatalf("staged single-line command must contain zero CR/LF, got %q", got)
	}
	waitUntil(t, tt, "Resize forwarded through shellReadinessConn", func() bool {
		return opened.conn.ResizeCount() > 0
	})
}

func TestShellStageMultiLineBracketedPasteDoesNotRun(t *testing.T) {
	const (
		tid      = "thr-stage-multiline-bracket"
		worktree = "/tmp/nova-worktree-multi"
	)
	_, _, rec, tt := newWorkspaceStageTest(t, tid, worktree,
		"Run both:\n\n```bash\necho line1\necho line2\n```\n",
		func(_ int, conn *fakePTYConn) {
			conn.Emit("\x1b[?2004h")
		},
	)

	buttons := playButtonCenters(tt)
	if len(buttons) != 1 {
		t.Fatalf("expected 1 play button, got %d", len(buttons))
	}
	tt.ClickAt(buttons[0])

	waitUntil(t, tt, "PTY open", func() bool {
		return rec.count() == 1
	})
	conn := rec.get(0).conn

	want := "\x1b[200~echo line1 && echo line2\x1b[201~"
	waitUntil(t, tt, "multi-line bracketed paste", func() bool {
		return conn.Written() == want
	})
	if strings.ContainsAny(conn.Written(), "\r\n") {
		t.Fatalf("multi-line bracketed paste pressed Return: %q", conn.Written())
	}
}

func TestShellStageSendsAHereDocumentAsOneLine(t *testing.T) {
	_, _, rec, tt := newWorkspaceStageTest(t, "thr-stage-heredoc", "/tmp/nova-worktree-heredoc",
		"```bash\ncat <<EOF\necho 'no'\nEOF\n```\n",
		func(_ int, conn *fakePTYConn) { conn.Emit("\x1b[?2004h") },
	)
	tt.ClickAt(playButtonCenters(tt)[0])
	want := "\x1b[200~" + `eval "$(printf 'cat <<EOF\necho \047no\047\nEOF')"` + "\x1b[201~"
	waitUntil(t, tt, "the here-document", func() bool { return rec.count() == 1 && rec.get(0).conn.Written() == want })
}

func TestShellStageMultiLinePlainFallbackFlattensWithoutNewlines(t *testing.T) {
	const (
		tid      = "thr-stage-plain"
		worktree = "/tmp/nova-worktree-plain"
	)
	_, _, rec, tt := newWorkspaceStageTest(t, tid, worktree,
		"Plain shell:\n\n```sh\necho one\necho two\n```\n",
		func(_ int, conn *fakePTYConn) {
			conn.Emit("$ ")
		},
	)

	buttons := playButtonCenters(tt)
	if len(buttons) != 1 {
		t.Fatalf("expected 1 play button, got %d", len(buttons))
	}
	tt.ClickAt(buttons[0])

	waitUntil(t, tt, "PTY open", func() bool {
		return rec.count() == 1
	})
	conn := rec.get(0).conn

	want := "echo one && echo two"
	waitUntil(t, tt, "plain fallback delivery", func() bool {
		return conn.Written() == want
	})
	if strings.ContainsAny(conn.Written(), "\r\n") {
		t.Fatalf("plain fallback must contain zero CR/LF, got %q", conn.Written())
	}
}

func TestShellStageTwoBlocksReuseSameShellTab(t *testing.T) {
	const (
		tid      = "thr-stage-reuse"
		worktree = "/tmp/nova-worktree-reuse"
	)
	st, _, rec, tt := newWorkspaceStageTest(t, tid, worktree,
		"First:\n\n```bash\necho alpha\n```\n\nSecond:\n\n```zsh\necho beta\n```\n",
		func(_ int, conn *fakePTYConn) {
			conn.Emit("\x1b[?2004h")
		},
	)

	buttons := playButtonCenters(tt)
	if len(buttons) != 2 {
		t.Fatalf("expected 2 play buttons, got %d", len(buttons))
	}

	tt.ClickAt(buttons[0])
	waitUntil(t, tt, "first command staged", func() bool {
		return rec.count() == 1 && rec.get(0).conn.Written() == "\x1b[200~echo alpha\x1b[201~"
	})
	conn := rec.get(0).conn
	conn.ResetWritten()

	buttons = playButtonCenters(tt)
	if len(buttons) != 2 {
		t.Fatalf("expected 2 play buttons after Shell split opened, got %d", len(buttons))
	}
	tt.ClickAt(buttons[1])

	waitUntil(t, tt, "second command staged into reused shell", func() bool {
		return conn.Written() == "\x1b[200~echo beta\x1b[201~" && tt.Focused("Terminal")
	})

	st.OpenPaneTab(tid, "", state.PaneTab{Kind: state.PaneOverview, Title: "Overview", Closable: true})
	tt.Frame()
	conn.ResetWritten()

	buttons = playButtonCenters(tt)
	if len(buttons) != 2 {
		t.Fatalf("expected 2 play buttons after switching to Overview, got %d", len(buttons))
	}
	tt.ClickAt(buttons[0])
	waitUntil(t, tt, "remounted reused shell receives command and focus", func() bool {
		return conn.Written() == "\x1b[200~echo alpha\x1b[201~" && tt.Focused("Terminal")
	})

	if rec.count() != 1 {
		t.Fatalf("expected TerminalOpener called once for reused Shell tab, got %d", rec.count())
	}
	if countShellTabs(st, tid) != 1 {
		t.Fatalf("expected 1 Shell tab, got %d", countShellTabs(st, tid))
	}
}

func TestShellStageThreadIsolationUsesOwnWorktree(t *testing.T) {
	const (
		tidA = "thr-iso-a"
		tidB = "thr-iso-b"
		wtA  = "/tmp/nova-iso-alpha"
		wtB  = "/tmp/nova-iso-beta"
	)
	st := state.NewAppState(nil)
	st.Sound.SetMuted(true)
	st.UpsertThread(protocol.Thread{ID: tidA, Title: "Alpha", WorktreePath: wtA, Status: protocol.ThreadStatusIdle})
	st.UpsertThread(protocol.Thread{ID: tidB, Title: "Beta", WorktreePath: wtB, Status: protocol.ThreadStatusIdle})
	st.ActiveMessages[tidA] = []protocol.Message{
		{ID: "m-a", ThreadID: tidA, Role: protocol.RoleAssistant, Status: "complete", Text: "```bash\npwd # alpha\n```\n"},
	}
	st.ActiveMessages[tidB] = []protocol.Message{
		{ID: "m-b", ThreadID: tidB, Role: protocol.RoleAssistant, Status: "complete", Text: "```bash\npwd # beta\n```\n"},
	}

	rec := &fakePTYRecorder{
		onOpen: func(_ int, conn *fakePTYConn) {
			conn.Emit("\x1b[?2004h")
		},
	}
	mgr := panes.NewManager()
	mgr.TerminalOpener = rec.opener()
	defer mgr.Close()

	activeThread := ui.NewSignal(tidA)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(false, style.Color{})
		ui.DynamicOn(activeThread.Get, func(tid string) {
			thread.ThreadWorkspaceView(st, tid, mgr.RendererForThread(st, tid, nil))
		})
	}, 1280, 820)
	t.Cleanup(tt.Close)
	tt.Frame()

	buttonsA := playButtonCenters(tt)
	if len(buttonsA) != 1 {
		t.Fatalf("thread A expected 1 play button, got %d", len(buttonsA))
	}
	tt.ClickAt(buttonsA[0])
	waitUntil(t, tt, "thread A command staged", func() bool {
		return rec.count() == 1 && rec.get(0).conn.Written() == "\x1b[200~pwd # alpha\x1b[201~"
	})
	if got := rec.get(0).workspaceRoot; got != wtA {
		t.Fatalf("thread A terminal workspaceRoot = %q, want %q", got, wtA)
	}

	activeThread.Set(tidB)
	tt.Frame()
	buttonsB := playButtonCenters(tt)
	if len(buttonsB) != 1 {
		t.Fatalf("thread B expected 1 play button, got %d", len(buttonsB))
	}
	tt.ClickAt(buttonsB[0])
	waitUntil(t, tt, "thread B command staged", func() bool {
		return rec.count() == 2 && rec.get(1).conn.Written() == "\x1b[200~pwd # beta\x1b[201~"
	})
	if got := rec.get(1).workspaceRoot; got != wtB {
		t.Fatalf("thread B terminal workspaceRoot = %q, want %q", got, wtB)
	}
	if got := rec.get(0).conn.Written(); got != "\x1b[200~pwd # alpha\x1b[201~" {
		t.Fatalf("thread B click leaked into thread A PTY: %q", got)
	}
}

func TestShellStageExitedShellReconnectsAndDelivers(t *testing.T) {
	const (
		tid      = "thr-stage-reconnect"
		worktree = "/tmp/nova-worktree-reconnect"
	)
	st, _, rec, tt := newWorkspaceStageTest(t, tid, worktree,
		"Before exit:\n\n```bash\necho before\n```\n\nAfter exit:\n\n```bash\necho after\n```\n",
		func(_ int, conn *fakePTYConn) {
			conn.Emit("\x1b[?2004h")
		},
	)

	buttons := playButtonCenters(tt)
	if len(buttons) != 2 {
		t.Fatalf("expected 2 play buttons, got %d", len(buttons))
	}
	tt.ClickAt(buttons[0])
	waitUntil(t, tt, "initial command staged", func() bool {
		return rec.count() == 1 && rec.get(0).conn.Written() == "\x1b[200~echo before\x1b[201~"
	})

	rec.get(0).conn.Exit()
	waitUntil(t, tt, "shell marked exited", func() bool {
		return tt.HasText("Exited (0)")
	})

	buttons = playButtonCenters(tt)
	if len(buttons) != 2 {
		t.Fatalf("expected 2 play buttons after exit, got %d", len(buttons))
	}
	tt.ClickAt(buttons[1])

	waitUntil(t, tt, "reconnected PTY receives command and focus", func() bool {
		return rec.count() == 2 &&
			rec.get(1).conn.Written() == "\x1b[200~echo after\x1b[201~" &&
			tt.Focused("Terminal") &&
			!tt.HasText("Exited")
	})
	if rec.get(1).existingSessionID != "" {
		t.Fatalf("expected fresh session on reconnect, got existingSessionID=%q", rec.get(1).existingSessionID)
	}
	if rec.get(1).workspaceRoot != worktree {
		t.Fatalf("reconnected workspaceRoot = %q, want %q", rec.get(1).workspaceRoot, worktree)
	}
	if countShellTabs(st, tid) != 1 {
		t.Fatalf("expected 1 reused Shell tab after reconnect, got %d", countShellTabs(st, tid))
	}
}

// Cmd+J gives the shell the keyboard, and goes to the one the thread has
// (180).
func TestFocusShellGivesItTheKeyboard(t *testing.T) {
	const tid = "thr-focus"
	st, _, rec, tt := newWorkspaceStageTest(t, tid, "/tmp/nova-focus", "Hello", nil)
	st.FocusShell(tid)
	waitUntil(t, tt, "the terminal to have the keyboard", func() bool { return rec.count() == 1 && tt.Focused("Terminal") })
	if err := tt.Focus("Ask anything, / for commands, @ for context"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	st.FocusShell(tid)
	waitUntil(t, tt, "the same terminal to have it again", func() bool { return tt.Focused("Terminal") })
	if n := countShellTabs(st, tid); n != 1 {
		t.Fatalf("%d shells", n)
	}
}

// Threads on two machines may have the same folder. A shell, and the one that
// Restart puts in its place, is its own thread's whichever was shown last.
func TestShellStartsOnItsThreadsMachine(t *testing.T) {
	const root = "/work/repo"
	st := state.NewAppState(nil)
	want := map[string]terminals.Place{
		"thr-hub": {ThreadID: "thr-hub", Root: root},
		"thr-gpu": {HostID: "gpu", ThreadID: "thr-gpu", Root: root},
	}
	for id, p := range want {
		st.UpsertThread(protocol.Thread{ID: id, HostID: p.HostID, WorktreePath: root, Status: protocol.ThreadStatusIdle})
	}
	rec := &fakePTYRecorder{}
	mgr := panes.NewManager()
	mgr.TerminalOpener = rec.opener()
	t.Cleanup(mgr.Close)
	shown := ui.NewSignal("thr-hub")
	tt := ui.NewTester(func() {
		theme.ApplyTheme(false, style.Color{})
		ui.DynamicOn(shown.Get, func(tid string) {
			mgr.RenderPane(st, tid, state.PaneTab{ID: "tab", Kind: state.PaneShell, Title: "Shell"}, "side", true)
		})
	}, 960, 640)
	t.Cleanup(tt.Close)
	opened := func(n int, tid string) {
		t.Helper()
		waitUntil(t, tt, "a shell of "+tid, func() bool { return rec.count() == n && tt.HasText(fmt.Sprintf("sess-%d", n)) })
		if got := rec.get(n - 1).place; got != want[tid] {
			t.Errorf("shell %d is at %+v, want %+v", n, got, want[tid])
		}
	}
	opened(1, "thr-hub")
	shown.Set("thr-gpu")
	opened(2, "thr-gpu")
	tt.Click("Restart")
	opened(3, "thr-gpu")
	shown.Set("thr-hub")
	waitUntil(t, tt, "the first shell", func() bool { return tt.HasText("sess-1") })
	tt.Click("Restart")
	opened(4, "thr-hub")
}
