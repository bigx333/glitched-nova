// Package pty manages local pseudo-terminal (PTY) shell sessions for novad.
//
// It uses github.com/creack/pty to spawn isolated login shells with a sanitized
// environment, maintains a 1 MiB sequenced replay ring buffer per session,
// batches output in 2ms windows (flushing immediately on exit), enforces
// ordered per-terminal write/resize FIFO lanes, sizes shared PTYs to the
// smallest attached viewer (min cols, min rows), resyncs slow subscribers that
// overflow 8 MiB of queued output, and keeps detached/exited sessions alive
// until explicit kill or the 30-minute exited TTL expires.
package pty

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	creackpty "github.com/creack/pty"
	"github.com/google/uuid"

	"glitched-nova/internal/protocol"
)

const (
	// MaxTerminals caps the number of live + retained exited terminal sessions.
	MaxTerminals = 32
	// MaxInputBytes caps a single Write payload to 64 KiB.
	MaxInputBytes = 64 << 10
	// OutputBatchWindow coalesces bursty PTY reads into 2ms chunks.
	OutputBatchWindow = 2 * time.Millisecond
	// MaxQueuedOutputBytes triggers a clean overflow resync for stalled viewers (8 MiB).
	MaxQueuedOutputBytes = 8 << 20
	// ExitedTTL retains exited session replay buffers for 30 minutes before reaping.
	ExitedTTL = 30 * time.Minute
	// MaxInputClients bounds per-client input deduplication state.
	MaxInputClients = 16
	// DefaultCols is the fallback terminal width.
	DefaultCols = 80
	// DefaultRows is the fallback terminal height.
	DefaultRows = 24

	outputFlushBytes = 64 << 10
	maxCols          = 1000
	maxRows          = 500
)

var (
	ErrSessionNotFound  = errors.New("pty: terminal session not found")
	ErrSessionClosed    = errors.New("pty: terminal session is closed or exited")
	ErrTooManyTerminals = errors.New("too many shells are running: close a Shell tab or end one with exit first")
	ErrInputTooLarge    = errors.New("pty: input exceeds 64 KiB limit")
	ErrInvalidSize      = errors.New("pty: invalid terminal dimensions")
)

// FrameMirror is an optional headless-safe VT emulator hook (for example wrapping
// github.com/egoist/mygo/plugins/terminal Mirror when libghostty-vt is loaded by
// the desktop host). Because plugins/terminal imports mygo/ui and loads a native
// dylib, internal/daemon/runtime/pty keeps it strictly behind this interface so
// standalone novad and headless tests stay 100% pure Go.
type FrameMirror interface {
	Feed(data []byte)
	Resize(cols, rows int)
	SnapshotFrame() ([]byte, error)
	Close()
}

// MirrorFactory optionally constructs a FrameMirror for each newly created session.
type MirrorFactory func(cols, rows int) (FrameMirror, error)

// CreateParams configures a new PTY session.
type CreateParams struct {
	ID       string
	ThreadID string
	Title    string
	Cwd      string
	Shell    string
	Args     []string // Optional explicit args; when empty, login shell flag is used for interactive shells.
	Cols     int
	Rows     int
	Env      map[string]string
}

// Option configures a Manager.
type Option func(*Manager)

// WithMaxTerminals overrides MaxTerminals (defaults to 32).
func WithMaxTerminals(n int) Option {
	return func(m *Manager) {
		if n > 0 {
			m.maxTerminals = n
		}
	}
}

// WithReplayBytes overrides MaxReplayBytes (defaults to 1 MiB).
func WithReplayBytes(n int) Option {
	return func(m *Manager) {
		if n > 0 {
			m.replayBytes = n
		}
	}
}

// WithMaxQueuedOutput overrides MaxQueuedOutputBytes (defaults to 8 MiB).
func WithMaxQueuedOutput(n int) Option {
	return func(m *Manager) {
		if n > 0 {
			m.maxQueuedOutput = n
		}
	}
}

// WithBatchWindow overrides OutputBatchWindow (defaults to 2ms).
func WithBatchWindow(d time.Duration) Option {
	return func(m *Manager) {
		if d > 0 {
			m.batchWindow = d
		}
	}
}

// WithExitedTTL overrides ExitedTTL (defaults to 30m).
func WithExitedTTL(d time.Duration) Option {
	return func(m *Manager) {
		if d > 0 {
			m.exitedTTL = d
		}
	}
}

// WithMirrorFactory attaches an optional FrameMirror factory for VT frame resync snapshots.
func WithMirrorFactory(fn MirrorFactory) Option {
	return func(m *Manager) {
		m.mirrorFactory = fn
	}
}

// WithOnEvent registers an optional callback invoked for every TerminalEvent emitted
// by any session (useful for bridging into the daemon realtime event hub).
func WithOnEvent(fn func(protocol.TerminalEvent)) Option {
	return func(m *Manager) {
		m.onEvent = fn
	}
}

// Manager owns all active and recently exited PTY sessions.
type Manager struct {
	mu              sync.RWMutex
	sessions        map[string]*session
	closed          bool
	maxTerminals    int
	replayBytes     int
	maxQueuedOutput int
	batchWindow     time.Duration
	exitedTTL       time.Duration
	mirrorFactory   MirrorFactory
	onEvent         func(protocol.TerminalEvent)

	stopReaper chan struct{}
	reaperDone chan struct{}
}

// NewManager creates a new PTY Manager and starts its background exited-session reaper.
func NewManager(opts ...Option) *Manager {
	m := &Manager{
		sessions:        make(map[string]*session),
		maxTerminals:    MaxTerminals,
		replayBytes:     MaxReplayBytes,
		maxQueuedOutput: MaxQueuedOutputBytes,
		batchWindow:     OutputBatchWindow,
		exitedTTL:       ExitedTTL,
		stopReaper:      make(chan struct{}),
		reaperDone:      make(chan struct{}),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	go m.reaperLoop()
	return m
}

func (m *Manager) reaperLoop() {
	defer close(m.reaperDone)
	interval := m.exitedTTL / 4
	if interval < 25*time.Millisecond {
		interval = 25 * time.Millisecond
	}
	if interval > time.Minute {
		interval = time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopReaper:
			return
		case now := <-ticker.C:
			m.reapExpired(now)
		}
	}
}

func (m *Manager) reapExpired(now time.Time) {
	var expired []*session
	m.mu.Lock()
	for id, s := range m.sessions {
		s.mu.Lock()
		isExpired := !s.running && s.exitedAt != nil && now.Sub(*s.exitedAt) >= m.exitedTTL
		s.mu.Unlock()
		if isExpired {
			expired = append(expired, s)
			delete(m.sessions, id)
		}
	}
	m.mu.Unlock()

	for _, s := range expired {
		s.cleanupFinal()
	}
}

// dropEndedLocked makes room for one more shell, if there is none, by forgetting
// the one that ended first.
func (m *Manager) dropEndedLocked() *session {
	if len(m.sessions) < m.maxTerminals {
		return nil
	}
	var first *session
	var at time.Time
	for _, s := range m.sessions {
		s.mu.Lock()
		if !s.running && s.exitedAt != nil && (first == nil || s.exitedAt.Before(at)) {
			first, at = s, *s.exitedAt
		}
		s.mu.Unlock()
	}
	if first != nil {
		delete(m.sessions, first.id)
	}
	return first
}

// Create spawns a new PTY shell session.
func (m *Manager) Create(ctx context.Context, params CreateParams) (protocol.TerminalSession, error) {
	if ctx != nil && ctx.Err() != nil {
		return protocol.TerminalSession{}, ctx.Err()
	}

	cols, rows := normalizeSize(params.Cols, params.Rows)
	cwd := strings.TrimSpace(params.Cwd)
	if cwd == "" {
		home, err := os.UserHomeDir()
		if err == nil && home != "" {
			cwd = home
		} else {
			cwd, _ = os.Getwd()
		}
	}
	if info, err := os.Stat(cwd); err != nil || !info.IsDir() {
		return protocol.TerminalSession{}, fmt.Errorf("pty: invalid cwd %q: %w", cwd, err)
	}

	shell, args := resolveShell(params.Shell, params.Args)
	id := strings.TrimSpace(params.ID)
	if id == "" {
		id = "term_" + uuid.NewString()
	}

	// Reap any already-expired sessions before checking the cap.
	m.reapExpired(time.Now())

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return protocol.TerminalSession{}, ErrSessionClosed
	}
	if _, exists := m.sessions[id]; exists {
		m.mu.Unlock()
		return protocol.TerminalSession{}, fmt.Errorf("pty: session %q already exists", id)
	}
	ended := m.dropEndedLocked()
	full := len(m.sessions) >= m.maxTerminals
	m.mu.Unlock()
	if ended != nil {
		ended.cleanupFinal()
	}
	if full {
		return protocol.TerminalSession{}, ErrTooManyTerminals
	}

	cmd := exec.Command(shell, args...)
	cmd.Dir = cwd
	cmd.Env = BuildCleanEnv(os.Environ(), params.Env)

	ptmx, err := creackpty.StartWithSize(cmd, &creackpty.Winsize{
		Cols: uint16(cols),
		Rows: uint16(rows),
	})
	if err != nil {
		return protocol.TerminalSession{}, fmt.Errorf("pty: start %s: %w", shell, err)
	}

	var mirror FrameMirror
	if m.mirrorFactory != nil {
		if fm, fmErr := m.mirrorFactory(cols, rows); fmErr == nil {
			mirror = fm
		}
	}

	title := strings.TrimSpace(params.Title)
	if title == "" {
		title = filepath.Base(shell)
	}

	now := time.Now().UTC()
	s := &session{
		id:              id,
		threadID:        params.ThreadID,
		title:           title,
		cwd:             cwd,
		shell:           shell,
		cols:            cols,
		rows:            rows,
		pid:             cmd.Process.Pid,
		running:         true,
		createdAt:       now,
		cmd:             cmd,
		ptmx:            ptmx,
		ring:            newReplayRing(m.replayBytes),
		mirror:          mirror,
		viewers:         make(map[string]*viewerState),
		clientInputSeq:  make(map[string]uint64),
		lane:            make(chan laneOp, 256),
		laneStop:        make(chan struct{}),
		laneDone:        make(chan struct{}),
		readerDone:      make(chan struct{}),
		maxQueuedOutput: m.maxQueuedOutput,
		batchWindow:     m.batchWindow,
		onEvent:         m.onEvent,
	}

	m.mu.Lock()
	if m.closed || len(m.sessions) >= m.maxTerminals {
		closed := m.closed
		m.mu.Unlock()
		_ = terminateSession(cmd.Process.Pid)
		_ = ptmx.Close()
		_ = cmd.Wait()
		if mirror != nil {
			mirror.Close()
		}
		if closed {
			return protocol.TerminalSession{}, ErrSessionClosed
		}
		return protocol.TerminalSession{}, ErrTooManyTerminals
	}
	m.sessions[id] = s
	m.mu.Unlock()

	go s.runLane()
	go s.readAndWaitLoop()

	return s.snapshot(), nil
}

// List returns snapshots of all sessions (filtered by threadID when non-empty),
// sorted by creation time ascending.
func (m *Manager) List(threadID string) []protocol.TerminalSession {
	m.mu.RLock()
	sessions := make([]*session, 0, len(m.sessions))
	for _, s := range m.sessions {
		if threadID == "" || s.threadID == threadID {
			sessions = append(sessions, s)
		}
	}
	m.mu.RUnlock()

	out := make([]protocol.TerminalSession, 0, len(sessions))
	for _, s := range sessions {
		out = append(out, s.snapshot())
	}
	nameForeground(out)
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out
}

// Get returns a single terminal session snapshot.
func (m *Manager) Get(id string) (protocol.TerminalSession, bool) {
	m.mu.RLock()
	s, ok := m.sessions[id]
	m.mu.RUnlock()
	if !ok {
		return protocol.TerminalSession{}, false
	}
	return s.snapshot(), true
}

// ActivePIDs returns PIDs of all currently running PTY sessions (optionally filtered by threadID).
func (m *Manager) ActivePIDs(threadID string) []int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var pids []int
	for _, s := range m.sessions {
		if threadID != "" && s.threadID != threadID {
			continue
		}
		s.mu.Lock()
		if s.running && s.pid > 0 {
			pids = append(pids, s.pid)
		}
		s.mu.Unlock()
	}
	return pids
}

// Subscription represents an attached viewer stream for a PTY session.
type Subscription struct {
	manager  *Manager
	termID   string
	viewerID string
	session  protocol.TerminalSession
	sub      *subscriber
	once     sync.Once
}

// Events returns the ordered stream of TerminalEvents for this subscriber.
func (s *Subscription) Events() <-chan protocol.TerminalEvent {
	return s.sub.out
}

// Send notes that ev goes out to the viewer now, and returns it with Shown set.
// Asking only then, one of two viewers that attach together gets it as new.
func (s *Subscription) Send(ev protocol.TerminalEvent) protocol.TerminalEvent {
	return s.sub.session.send(ev, s.sub.backlog)
}

// Session returns the session metadata snapshot captured at subscribe time.
func (s *Subscription) Session() protocol.TerminalSession {
	return s.session
}

// ViewerID returns the viewer identifier bound to this subscription.
func (s *Subscription) ViewerID() string {
	return s.viewerID
}

// Close detaches the viewer without killing the underlying PTY session.
func (s *Subscription) Close() {
	s.once.Do(func() {
		s.manager.Unsubscribe(s.termID, s.viewerID)
	})
}

// Subscribe attaches viewerID to session id, replays missed events after afterSeq,
// registers the viewer's viewport size (resizing the PTY to min across all viewers),
// and streams live output.
func (m *Manager) Subscribe(id, viewerID string, afterSeq int64, cols, rows int) (*Subscription, error) {
	m.mu.RLock()
	s, ok := m.sessions[id]
	m.mu.RUnlock()
	if !ok {
		return nil, ErrSessionNotFound
	}
	if strings.TrimSpace(viewerID) == "" {
		viewerID = "viewer_" + uuid.NewString()
	}

	sub, snap := s.subscribe(viewerID, afterSeq, cols, rows)
	return &Subscription{
		manager:  m,
		termID:   id,
		viewerID: viewerID,
		session:  snap,
		sub:      sub,
	}, nil
}

// Unsubscribe detaches viewerID from session id without closing the PTY.
func (m *Manager) Unsubscribe(id, viewerID string) {
	m.mu.RLock()
	s, ok := m.sessions[id]
	m.mu.RUnlock()
	if !ok {
		return
	}
	s.unsubscribe(viewerID)
}

// Write queues raw input bytes onto the session's ordered FIFO lane (max 64 KiB).
func (m *Manager) Write(id string, data []byte) error {
	return m.WriteFromClient(id, "", 0, data)
}

// WriteFromClient queues raw input bytes with optional per-client inputSeq deduplication.
func (m *Manager) WriteFromClient(id, clientID string, inputSeq uint64, data []byte) error {
	if len(data) > MaxInputBytes {
		return ErrInputTooLarge
	}
	m.mu.RLock()
	s, ok := m.sessions[id]
	m.mu.RUnlock()
	if !ok {
		return ErrSessionNotFound
	}
	cp := make([]byte, len(data))
	copy(cp, data)
	return s.enqueueWrite(clientID, inputSeq, cp)
}

// Resize updates viewerID's desired viewport size and resizes the PTY to the minimum
// (cols, rows) across all attached viewers via the session's ordered FIFO lane.
func (m *Manager) Resize(id, viewerID string, cols, rows int) error {
	if cols <= 0 || rows <= 0 || cols > maxCols || rows > maxRows {
		return ErrInvalidSize
	}
	m.mu.RLock()
	s, ok := m.sessions[id]
	m.mu.RUnlock()
	if !ok {
		return ErrSessionNotFound
	}
	return s.enqueueResize(viewerID, cols, rows)
}

// Kill terminates the PTY session process group and marks it exited.
func (m *Manager) Kill(id string) error {
	m.mu.RLock()
	s, ok := m.sessions[id]
	m.mu.RUnlock()
	if !ok {
		return ErrSessionNotFound
	}
	s.kill()
	return nil
}

// CloseAll terminates all sessions and stops background goroutines cleanly.
func (m *Manager) CloseAll() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.closed = true
	sessions := make([]*session, 0, len(m.sessions))
	for _, s := range m.sessions {
		sessions = append(sessions, s)
	}
	m.sessions = make(map[string]*session)
	m.mu.Unlock()

	close(m.stopReaper)
	<-m.reaperDone

	for _, s := range sessions {
		s.kill()
		s.cleanupFinal()
	}
}

// --- Session internals ---

type laneOpKind int

const (
	laneWrite laneOpKind = iota
	laneResize
)

type laneOp struct {
	kind     laneOpKind
	clientID string
	inputSeq uint64
	data     []byte
	viewerID string
	cols     int
	rows     int
	done     chan error
}

type viewerState struct {
	sub  *subscriber
	cols int
	rows int
}

type session struct {
	mu       sync.Mutex
	// earlySizes are the sizes told by clients whose stream isn't attached yet.
	earlySizes map[string][2]int
	id       string
	threadID string
	title    string
	cwd      string
	shell    string
	cols     int
	rows     int
	pid      int
	running  bool
	exitCode *int
	createdAt time.Time
	exitedAt  *time.Time

	cmd    *exec.Cmd
	ptmx   *os.File
	ring   *replayRing
	mirror FrameMirror

	viewers          map[string]*viewerState
	shownSeq         int64 // the last event that a viewer was sent
	clientInputSeq   map[string]uint64
	clientInputOrder []string

	lane          chan laneOp
	laneStop      chan struct{}
	laneClosed    bool
	laneDone      chan struct{}
	readerDone    chan struct{}
	killOnce      sync.Once
	cleanupOnce   sync.Once

	maxQueuedOutput int
	batchWindow     time.Duration
	onEvent         func(protocol.TerminalEvent)
}

func (s *session) snapshot() protocol.TerminalSession {
	s.mu.Lock()
	defer s.mu.Unlock()
	var code *int
	if s.exitCode != nil {
		v := *s.exitCode
		code = &v
	}
	var exited *time.Time
	if s.exitedAt != nil {
		t := *s.exitedAt
		exited = &t
	}
	return protocol.TerminalSession{
		ID:        s.id,
		ThreadID:  s.threadID,
		Title:     s.title,
		Cwd:       s.cwd,
		Shell:     s.shell,
		Cols:      s.cols,
		Rows:      s.rows,
		PID:       s.pid,
		Running:   s.running,
		ExitCode:  code,
		LastSeq:   s.ring.lastSeq(),
		CreatedAt: s.createdAt,
		ExitedAt:  exited,
	}
}

func (s *session) subscribe(viewerID string, afterSeq int64, cols, rows int) (*subscriber, protocol.TerminalSession) {
	s.mu.Lock()
	// Replace any existing subscription for the same viewerID.
	if prev, exists := s.viewers[viewerID]; exists {
		prev.sub.close()
		delete(s.viewers, viewerID)
	}

	sub := newSubscriber(s, s.maxQueuedOutput)
	sub.backlog = s.ring.lastSeq()
	vs := &viewerState{sub: sub}
	if cols > 0 && rows > 0 && cols <= maxCols && rows <= maxRows {
		vs.cols = cols
		vs.rows = rows
	} else if size, told := s.earlySizes[viewerID]; told {
		vs.cols, vs.rows = size[0], size[1]
	}
	delete(s.earlySizes, viewerID)

	// Build initial replay queue while holding s.mu so no live event is missed or duplicated.
	events, gap := s.ring.replayAfter(afterSeq)
	if gap {
		for _, ev := range s.resyncLocked() {
			sub.enqueue(ev, 0)
		}
		if !s.running && s.exitCode != nil {
			code := *s.exitCode
			sub.enqueue(protocol.TerminalEvent{
				TerminalID: s.id,
				Seq:        s.ring.lastSeq(),
				Kind:       protocol.TerminalEventExit,
				ExitCode:   &code,
				Timestamp:  time.Now().UTC(),
			}, 0)
		}
	} else {
		for _, ev := range events {
			rawLen := 0
			if ev.Kind == protocol.TerminalEventData {
				rawLen = base64DecodedLen(ev.DataBase64)
			}
			sub.enqueue(ev, rawLen)
		}
	}

	s.viewers[viewerID] = vs
	s.recomputeSizeLocked()
	snap := s.snapshotLocked()
	s.mu.Unlock()

	sub.start()
	return sub, snap
}

func (s *session) snapshotLocked() protocol.TerminalSession {
	var code *int
	if s.exitCode != nil {
		v := *s.exitCode
		code = &v
	}
	var exited *time.Time
	if s.exitedAt != nil {
		t := *s.exitedAt
		exited = &t
	}
	return protocol.TerminalSession{
		ID:        s.id,
		ThreadID:  s.threadID,
		Title:     s.title,
		Cwd:       s.cwd,
		Shell:     s.shell,
		Cols:      s.cols,
		Rows:      s.rows,
		PID:       s.pid,
		Running:   s.running,
		ExitCode:  code,
		LastSeq:   s.ring.lastSeq(),
		CreatedAt: s.createdAt,
		ExitedAt:  exited,
	}
}

func (s *session) unsubscribe(viewerID string) {
	s.mu.Lock()
	vs, ok := s.viewers[viewerID]
	if ok {
		delete(s.viewers, viewerID)
		s.recomputeSizeLocked()
	}
	s.mu.Unlock()
	if ok {
		vs.sub.close()
	}
}

func (s *session) enqueueWrite(clientID string, inputSeq uint64, data []byte) error {
	done := make(chan error, 1)
	s.mu.Lock()
	if !s.running || s.laneClosed {
		s.mu.Unlock()
		return ErrSessionClosed
	}
	op := laneOp{
		kind:     laneWrite,
		clientID: clientID,
		inputSeq: inputSeq,
		data:     data,
		done:     done,
	}
	lane := s.lane
	s.mu.Unlock()

	select {
	case lane <- op:
	case <-s.laneStop:
		return ErrSessionClosed
	case <-s.laneDone:
		return ErrSessionClosed
	}
	select {
	case err := <-done:
		return err
	case <-s.laneDone:
		return ErrSessionClosed
	}
}

func (s *session) enqueueResize(viewerID string, cols, rows int) error {
	done := make(chan error, 1)
	s.mu.Lock()
	if !s.running || s.laneClosed {
		s.mu.Unlock()
		return ErrSessionClosed
	}
	op := laneOp{
		kind:     laneResize,
		viewerID: viewerID,
		cols:     cols,
		rows:     rows,
		done:     done,
	}
	lane := s.lane
	s.mu.Unlock()

	select {
	case lane <- op:
	case <-s.laneStop:
		return ErrSessionClosed
	case <-s.laneDone:
		return ErrSessionClosed
	}
	select {
	case err := <-done:
		return err
	case <-s.laneDone:
		return ErrSessionClosed
	}
}

// runLane serializes writes and resizes in strict FIFO order for this terminal.
func (s *session) runLane() {
	defer close(s.laneDone)
	for {
		select {
		case <-s.laneStop:
			return
		case op := <-s.lane:
			switch op.kind {
			case laneWrite:
				op.done <- s.applyWrite(op.clientID, op.inputSeq, op.data)
			case laneResize:
				op.done <- s.applyResize(op.viewerID, op.cols, op.rows)
			}
		}
	}
}

func (s *session) applyWrite(clientID string, inputSeq uint64, data []byte) error {
	s.mu.Lock()
	if !s.running || s.ptmx == nil {
		s.mu.Unlock()
		return ErrSessionClosed
	}
	// Deduplicate replayed input per clientID when inputSeq is supplied.
	if clientID != "" && inputSeq > 0 {
		if prev, ok := s.clientInputSeq[clientID]; ok {
			if inputSeq <= prev {
				s.mu.Unlock()
				return nil
			}
			s.clientInputSeq[clientID] = inputSeq
		} else {
			if len(s.clientInputOrder) >= MaxInputClients {
				oldest := s.clientInputOrder[0]
				s.clientInputOrder = s.clientInputOrder[1:]
				delete(s.clientInputSeq, oldest)
			}
			s.clientInputOrder = append(s.clientInputOrder, clientID)
			s.clientInputSeq[clientID] = inputSeq
		}
	}
	ptmx := s.ptmx
	s.mu.Unlock()

	written := 0
	for written < len(data) {
		n, err := ptmx.Write(data[written:])
		if err != nil {
			return fmt.Errorf("pty: write failed: %w", err)
		}
		written += n
	}
	return nil
}

func (s *session) applyResize(viewerID string, cols, rows int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.running || s.ptmx == nil {
		return ErrSessionClosed
	}
	if viewerID != "" {
		if vs, ok := s.viewers[viewerID]; ok {
			vs.cols = cols
			vs.rows = rows
			return s.recomputeSizeLocked()
		}
	}
	// Its stream may still be on the way.
	if viewerID != "" && len(s.earlySizes) < 64 {
		if s.earlySizes == nil {
			s.earlySizes = make(map[string][2]int)
		}
		s.earlySizes[viewerID] = [2]int{cols, rows}
	}
	// If no tracked viewer matched, apply directly when no sized viewers are attached.
	hasSizedViewer := false
	for _, vs := range s.viewers {
		if vs.cols > 0 && vs.rows > 0 {
			hasSizedViewer = true
			break
		}
	}
	if !hasSizedViewer {
		return s.setPTYSizeLocked(cols, rows)
	}
	return s.recomputeSizeLocked()
}

// recomputeSizeLocked applies min(cols), min(rows) across all attached viewers
// that have positive dimensions.
func (s *session) recomputeSizeLocked() error {
	if !s.running || s.ptmx == nil {
		return nil
	}
	minC, minR := 0, 0
	for _, vs := range s.viewers {
		if vs.cols <= 0 || vs.rows <= 0 {
			continue
		}
		if minC == 0 || vs.cols < minC {
			minC = vs.cols
		}
		if minR == 0 || vs.rows < minR {
			minR = vs.rows
		}
	}
	if minC == 0 || minR == 0 {
		return nil
	}
	return s.setPTYSizeLocked(minC, minR)
}

func (s *session) setPTYSizeLocked(cols, rows int) error {
	if cols == s.cols && rows == s.rows {
		return nil
	}
	if err := creackpty.Setsize(s.ptmx, &creackpty.Winsize{
		Cols: uint16(cols),
		Rows: uint16(rows),
	}); err != nil {
		return fmt.Errorf("pty: resize: %w", err)
	}
	s.cols = cols
	s.rows = rows
	if s.mirror != nil {
		s.mirror.Resize(cols, rows)
	}
	return nil
}

func (s *session) readAndWaitLoop() {
	defer close(s.readerDone)

	chunks := make(chan []byte, 64)
	readDone := make(chan struct{})

	go func() {
		defer close(readDone)
		defer close(chunks)
		buf := make([]byte, 32<<10)
		for {
			n, err := s.ptmx.Read(buf)
			if n > 0 {
				cp := make([]byte, n)
				copy(cp, buf[:n])
				chunks <- cp
			}
			if err != nil {
				return
			}
		}
	}()

	// 2ms output batching loop with immediate flush on burst cap or EOF/exit.
	var pending []byte
	var timer *time.Timer
	var timerC <-chan time.Time

	flush := func() {
		if len(pending) == 0 {
			return
		}
		batch := pending
		pending = nil
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timerC = nil
		}
		s.publishData(batch)
	}

	for {
		select {
		case chunk, ok := <-chunks:
			if !ok {
				flush()
				goto exited
			}
			pending = append(pending, chunk...)
			if len(pending) >= outputFlushBytes {
				flush()
			} else if timerC == nil {
				if timer == nil {
					timer = time.NewTimer(s.batchWindow)
				} else {
					timer.Reset(s.batchWindow)
				}
				timerC = timer.C
			}
		case <-timerC:
			timerC = nil
			flush()
		}
	}

exited:
	<-readDone
	exitCode := 0
	if err := s.cmd.Wait(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = -1
		}
	}

	s.mu.Lock()
	_ = s.ptmx.Close()
	s.ptmx = nil
	s.running = false
	code := exitCode
	s.exitCode = &code
	now := time.Now().UTC()
	s.exitedAt = &now
	if !s.laneClosed {
		s.laneClosed = true
		close(s.laneStop)
	}
	ev := s.ring.appendExit(s.id, exitCode, now)
	subs := make([]*subscriber, 0, len(s.viewers))
	for _, vs := range s.viewers {
		subs = append(subs, vs.sub)
	}
	onEvent := s.onEvent
	s.mu.Unlock()

	for _, sub := range subs {
		sub.enqueue(ev, 0)
	}
	if onEvent != nil {
		onEvent(ev)
	}
}

func (s *session) publishData(data []byte) {
	now := time.Now().UTC()
	s.mu.Lock()
	if s.mirror != nil {
		s.mirror.Feed(data)
	}
	ev := s.ring.appendData(s.id, data, now)
	subs := make([]*subscriber, 0, len(s.viewers))
	for _, vs := range s.viewers {
		subs = append(subs, vs.sub)
	}
	onEvent := s.onEvent
	s.mu.Unlock()

	for _, sub := range subs {
		sub.enqueue(ev, len(data))
	}
	if onEvent != nil {
		onEvent(ev)
	}
}

// send notes that ev goes to a viewer. What came after its backlog is live and
// never counts as shown: another viewer may have it but not answer, as a phone
// in the background.
func (s *session) send(ev protocol.TerminalEvent, backlog int64) protocol.TerminalEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ev.Kind == protocol.TerminalEventData && ev.Seq <= backlog {
		ev.Shown = ev.Seq <= s.shownSeq
	}
	s.shownSeq = max(s.shownSeq, ev.Seq)
	return ev
}

// resyncLocked returns what brings a viewer up to date that missed output: a
// resync with what a viewer was sent before, and then the rest, which may ask
// the terminal something that is still open.
func (s *session) resyncLocked() []protocol.TerminalEvent {
	ev := protocol.TerminalEvent{
		TerminalID: s.id,
		Seq:        s.ring.lastSeq(),
		Kind:       protocol.TerminalEventResync,
		Timestamp:  time.Now().UTC(),
		Shown:      true,
	}
	if s.mirror != nil {
		if frame, err := s.mirror.SnapshotFrame(); err == nil && len(frame) > 0 {
			ev.DataBase64 = base64.StdEncoding.EncodeToString(frame)
			return []protocol.TerminalEvent{ev}
		}
	}
	data, rest := s.ring.snapshot(s.shownSeq)
	ev.Seq = min(ev.Seq, s.shownSeq)
	ev.DataBase64 = base64.StdEncoding.EncodeToString(data)
	return append([]protocol.TerminalEvent{ev}, rest...)
}

func (s *session) kill() {
	s.killOnce.Do(func() {
		s.mu.Lock()
		pid := s.pid
		ptmx := s.ptmx
		running := s.running
		s.running = false
		if !s.laneClosed {
			s.laneClosed = true
			close(s.laneStop)
		}
		s.mu.Unlock()

		if running && pid > 0 {
			_ = terminateSession(pid)
		}
		<-s.laneDone
		if ptmx != nil {
			_ = ptmx.Close()
		}
		<-s.readerDone
	})
}

func (s *session) cleanupFinal() {
	s.cleanupOnce.Do(func() {
		s.mu.Lock()
		subs := make([]*subscriber, 0, len(s.viewers))
		for k, vs := range s.viewers {
			subs = append(subs, vs.sub)
			delete(s.viewers, k)
		}
		if s.mirror != nil {
			s.mirror.Close()
			s.mirror = nil
		}
		s.mu.Unlock()

		for _, sub := range subs {
			sub.close()
		}
	})
}

// --- Subscriber with 8 MiB overflow resync ---

type queuedEvent struct {
	ev       protocol.TerminalEvent
	rawBytes int
}

type subscriber struct {
	session        *session
	maxQueuedBytes int
	backlog        int64 // the last event from before it attached
	mu             sync.Mutex
	queue          []queuedEvent
	queuedBytes    int
	inFlightBytes  int
	inFlight       bool
	needsResync    bool
	closed         bool
	notify         chan struct{}
	done           chan struct{}
	out            chan protocol.TerminalEvent
	closeOnce      sync.Once
}

func newSubscriber(s *session, maxQueuedBytes int) *subscriber {
	if maxQueuedBytes <= 0 {
		maxQueuedBytes = MaxQueuedOutputBytes
	}
	return &subscriber{
		session:        s,
		maxQueuedBytes: maxQueuedBytes,
		notify:         make(chan struct{}, 1),
		done:           make(chan struct{}),
		out:            make(chan protocol.TerminalEvent),
	}
}

func (sub *subscriber) start() {
	go sub.pump()
}

func (sub *subscriber) enqueue(ev protocol.TerminalEvent, rawBytes int) {
	sub.mu.Lock()
	if sub.closed {
		sub.mu.Unlock()
		return
	}
	if sub.needsResync {
		// Wait until pump snapshots latest state before accumulating fresh deltas.
		// Still ensure an Exit event isn't lost once resynced.
		if ev.Kind == protocol.TerminalEventExit {
			sub.queue = append(sub.queue, queuedEvent{ev: ev, rawBytes: 0})
		}
		sub.mu.Unlock()
		sub.signal()
		return
	}
	if sub.queuedBytes+sub.inFlightBytes+rawBytes > sub.maxQueuedBytes && (len(sub.queue) > 0 || sub.inFlight) {
		// Overflow! Drop backlog and trigger a clean resync snapshot.
		sub.queue = nil
		sub.queuedBytes = 0
		sub.needsResync = true
		if ev.Kind == protocol.TerminalEventExit {
			sub.queue = append(sub.queue, queuedEvent{ev: ev, rawBytes: 0})
		}
		sub.mu.Unlock()
		sub.signal()
		return
	}
	sub.queue = append(sub.queue, queuedEvent{ev: ev, rawBytes: rawBytes})
	sub.queuedBytes += rawBytes
	sub.mu.Unlock()
	sub.signal()
}

func (sub *subscriber) signal() {
	select {
	case sub.notify <- struct{}{}:
	default:
	}
}

func (sub *subscriber) pump() {
	defer close(sub.out)
	var resynced int64 // the last event in a resync; its output may be queued too
	for {
		sub.mu.Lock()
		if sub.closed {
			sub.mu.Unlock()
			return
		}
		if sub.needsResync {
			sub.needsResync = false
			sub.inFlight = true
			sub.inFlightBytes = 0
			sub.mu.Unlock()
			sub.session.mu.Lock()
			events := sub.session.resyncLocked()
			resynced = sub.session.ring.lastSeq()
			sub.session.mu.Unlock()
			for _, ev := range events {
				select {
				case sub.out <- ev:
				case <-sub.done:
					return
				}
			}
			sub.mu.Lock()
			sub.inFlight = false
			sub.mu.Unlock()
			continue
		}
		if len(sub.queue) == 0 {
			sub.mu.Unlock()
			select {
			case <-sub.notify:
				continue
			case <-sub.done:
				return
			}
		}
		item := sub.queue[0]
		sub.queue[0] = queuedEvent{}
		sub.queue = sub.queue[1:]
		sub.queuedBytes -= item.rawBytes
		if len(sub.queue) == 0 {
			sub.queue = nil
			sub.queuedBytes = 0
		}
		if item.ev.Kind == protocol.TerminalEventData && item.ev.Seq <= resynced {
			sub.mu.Unlock()
			continue
		}
		sub.inFlight = true
		sub.inFlightBytes = item.rawBytes
		sub.mu.Unlock()

		select {
		case sub.out <- item.ev:
			sub.mu.Lock()
			sub.inFlight = false
			sub.inFlightBytes = 0
			sub.mu.Unlock()
		case <-sub.done:
			return
		}
	}
}

func (sub *subscriber) close() {
	sub.closeOnce.Do(func() {
		sub.mu.Lock()
		sub.closed = true
		sub.queue = nil
		sub.queuedBytes = 0
		sub.mu.Unlock()
		close(sub.done)
	})
}

// --- Environment hygiene & helpers ---

var blockedEnvExact = map[string]bool{
	"TMUX":              true,
	"TMUX_PANE":         true,
	"STY":               true,
	"WINDOW":            true,
	"PORT":              true,
	"NOVA_REMOTE_TOKEN": true,
	"NOVA_HUB_TOKEN":    true,
}

var blockedEnvPrefixes = []string{
	"ZELLIJ",
	"ELECTRON_",
	"MYGO_",
}

// IsBlockedEnvKey reports whether an environment variable name is stripped by
// the clean shell environment blocklist.
func IsBlockedEnvKey(key string) bool {
	if blockedEnvExact[key] {
		return true
	}
	for _, prefix := range blockedEnvPrefixes {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// BuildCleanEnv filters baseEnv through the blocklist, injects TERM=xterm-256color
// and COLORTERM=truecolor, and applies explicit overrides.
func BuildCleanEnv(baseEnv []string, overrides map[string]string) []string {
	merged := make(map[string]string, len(baseEnv)+len(overrides)+2)
	for _, entry := range baseEnv {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || k == "" {
			continue
		}
		if IsBlockedEnvKey(k) {
			continue
		}
		merged[k] = v
	}
	merged["TERM"] = "xterm-256color"
	merged["COLORTERM"] = "truecolor"
	for k, v := range overrides {
		if k == "" {
			continue
		}
		merged[k] = v
	}
	out := make([]string, 0, len(merged))
	for k, v := range merged {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

func resolveShell(requested string, explicitArgs []string) (string, []string) {
	shell := strings.TrimSpace(requested)
	if shell == "" {
		shell = strings.TrimSpace(os.Getenv("SHELL"))
	}
	if shell == "" {
		if runtime.GOOS == "darwin" {
			shell = "/bin/zsh"
		} else {
			shell = "/bin/sh"
		}
	}
	if len(explicitArgs) > 0 {
		cp := make([]string, len(explicitArgs))
		copy(cp, explicitArgs)
		return shell, cp
	}
	base := filepath.Base(shell)
	switch base {
	case "zsh", "bash", "fish":
		return shell, []string{"-l"}
	default:
		return shell, nil
	}
}

func normalizeSize(cols, rows int) (int, int) {
	if cols <= 0 || cols > maxCols {
		cols = DefaultCols
	}
	if rows <= 0 || rows > maxRows {
		rows = DefaultRows
	}
	return cols, rows
}

func base64DecodedLen(s string) int {
	if s == "" {
		return 0
	}
	return base64.StdEncoding.DecodedLen(len(s))
}
