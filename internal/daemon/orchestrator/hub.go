// Package orchestrator implements the Nova daemon's realtime event fan-out
// hubs, per-thread serialized command orchestration engine, durable outbox
// workers, crash recovery, and cron automation scheduler.
package orchestrator

import (
	"context"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"glitched-nova/internal/protocol"
)

const (
	// DefaultCoalesceWindow is the 50ms live coalescing window for rapid text,
	// reasoning, and running tool-activity deltas (T3 Code ThreadLiveEventCoalescer).
	DefaultCoalesceWindow = 50 * time.Millisecond
	// DefaultCoalesceMaxPending forces an early coalescer flush if pending items hit 512.
	DefaultCoalesceMaxPending = 512
	// defaultSubBuffer sizes each subscriber's raw inbound channel.
	defaultSubBuffer = 512

	// CommandOutputHub constants matching T3 Code's Event-Store Bypass design.
	MaxLiveCommands         = 64
	MaxFinishedCommands     = 16
	CommandCoalesceInterval = 100 * time.Millisecond
	CommandTailReplaceBytes = 16 * 1024
	CommandMaxTailBytes     = 64 * 1024
)

// EventFilter scopes an EventPubSub subscription to matching tables, project,
// thread, or delta kinds. Zero fields match all events.
type EventFilter struct {
	HostID     string
	Tables     map[string]bool
	ProjectID  string
	ThreadID   string
	Kinds      map[protocol.DeltaKind]bool
	HintsOnly  bool
	DeltasOnly bool
	ForHub     bool // the subscriber is another hub: gets events as merged by the hub they are from
}

// Matches returns true when ev satisfies all configured filter predicates.
func (f EventFilter) Matches(ev protocol.RealtimeEvent) bool {
	switch ev.Type {
	case protocol.RealtimeHint:
		if f.DeltasOnly || ev.Hint == nil {
			return false
		}
		if f.HostID != "" {
			if f.HostID == "local" {
				if ev.Hint.Scopes.HostID != "" && ev.Hint.Scopes.HostID != "local" {
					return false
				}
			} else if ev.Hint.Scopes.HostID != f.HostID {
				return false
			}
		}
		if len(f.Tables) > 0 && !f.Tables[ev.Hint.Table] {
			return false
		}
		if f.ProjectID != "" && ev.Hint.Scopes.ProjectID != "" && ev.Hint.Scopes.ProjectID != f.ProjectID {
			return false
		}
		if f.ProjectID != "" && ev.Hint.Scopes.ProjectID == "" {
			// When scoped to a project, only deliver hints bound to that project
			// (unless it's a project table hint whose EntityID matches).
			if ev.Hint.Table != protocol.TableProjects || ev.Hint.EntityID != f.ProjectID {
				return false
			}
		}
		if f.ThreadID != "" {
			s := ev.Hint.Scopes
			if s.ThreadID != f.ThreadID && s.RootThreadID != f.ThreadID &&
				!(ev.Hint.Table == protocol.TableThreads && ev.Hint.EntityID == f.ThreadID) {
				return false
			}
		}
		return true

	case protocol.RealtimeDelta:
		if f.HintsOnly || ev.Delta == nil {
			return false
		}
		if f.HostID != "" {
			if f.HostID == "local" {
				if ev.Delta.HostID != "" && ev.Delta.HostID != "local" {
					return false
				}
			} else if ev.Delta.HostID != f.HostID {
				return false
			}
		}
		if len(f.Kinds) > 0 && !f.Kinds[ev.Delta.Kind] {
			return false
		}
		if f.ThreadID != "" && ev.Delta.ThreadID != f.ThreadID {
			return false
		}
		if f.ProjectID != "" && ev.Delta.GitChange != nil && ev.Delta.GitChange.ProjectID != "" && ev.Delta.GitChange.ProjectID != f.ProjectID {
			return false
		}
		return true

	default:
		return false
	}
}

// EventSubscription delivers ordered, coalesced RealtimeEvents to one viewer.
type EventSubscription struct {
	id     uint64
	hub    *EventPubSub
	filter EventFilter

	rawCh  chan protocol.RealtimeEvent
	outCh  chan protocol.RealtimeEvent
	doneCh chan struct{}

	closeOnce sync.Once
	closed    atomic.Bool

	sendMu sync.Mutex
	err    error // see Err; when set, rawCh is closed
}

// Events returns the read-only channel of delivered RealtimeEvents.
func (s *EventSubscription) Events() <-chan protocol.RealtimeEvent {
	return s.outCh
}

// Err returns why Events ended: an events_missed error when the subscriber
// didn't get all events, or nil.
func (s *EventSubscription) Err() error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	return s.err
}

func (s *EventSubscription) send(ev protocol.RealtimeEvent) {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if s.err != nil {
		return
	}
	select {
	case s.rawCh <- ev:
	default:
		s.endLocked("it is too far behind")
	}
}

// endLocked ends Events once the subscriber has read what is queued. Clients
// then subscribe again and reload.
func (s *EventSubscription) endLocked(why string) {
	if s.err != nil {
		return
	}
	s.err = protocol.NewRPCError(protocol.ErrCodeEventsMissed, "some events were missed: subscribe again and reload", true)
	close(s.rawCh)
	log.Printf("orchestrator: ending the events of subscriber %d, so that it reloads: %s", s.id, why)
}

func (s *EventSubscription) end(why string) {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	s.endLocked(why)
}

// Close unsubscribes from the hub and terminates the coalescer goroutine.
func (s *EventSubscription) Close() {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		s.hub.removeSubscriber(s.id)
		close(s.doneCh)
	})
}

// EventPubSub fans out post-commit HintEvents and live streaming DeltaEvents
// to scoped subscribers with SubscribeBeforeSnapshot race elimination and a
// 50ms live coalescer.
type EventPubSub struct {
	mu             sync.RWMutex
	nextID         uint64
	subs           map[uint64]*EventSubscription
	coalesceWindow time.Duration
	closed         bool
	forHubs        *EventSubscription // see startMergingForHubsLocked

	seen    seenEvents
	relayMu sync.Mutex
}

// NewEventPubSub creates a new EventPubSub with the given coalescing window
// (defaults to 50ms when <= 0).
func NewEventPubSub(coalesceWindow time.Duration) *EventPubSub {
	if coalesceWindow <= 0 {
		coalesceWindow = DefaultCoalesceWindow
	}
	return &EventPubSub{
		subs:           make(map[uint64]*EventSubscription),
		coalesceWindow: coalesceWindow,
	}
}

// Publish broadcasts a RealtimeEvent to every matching subscriber without
// blocking on slow consumers: one whose queue is full is cut off, see Err.
func (h *EventPubSub) Publish(ev protocol.RealtimeEvent) {
	h.seen.add(eventKeyOf(ev), true)
	h.sendTo(ev, func(f EventFilter) bool { return !f.ForHub })
	h.mu.RLock()
	forHubs := h.forHubs
	h.mu.RUnlock()
	if forHubs != nil {
		forHubs.send(ev)
	}
}

func (h *EventPubSub) sendTo(ev protocol.RealtimeEvent, to func(EventFilter) bool) {
	h.mu.RLock()
	targets := make([]*EventSubscription, 0, len(h.subs))
	for _, sub := range h.subs {
		if sub.filter.Matches(ev) && to(sub.filter) {
			targets = append(targets, sub)
		}
	}
	h.mu.RUnlock()

	for _, sub := range targets {
		sub.send(ev)
	}
}

// HostEventsMissed has the subscribers that follow hostID reload, because this
// daemon missed events of that host itself. It leaves out other hubs: two that
// follow each other would keep passing it on.
func (h *EventPubSub) HostEventsMissed(hostID string) {
	h.mu.RLock()
	var targets []*EventSubscription
	for _, sub := range h.subs {
		f := sub.filter
		if (f.HostID == "" || f.HostID == hostID) && f.ThreadID == "" && !f.DeltasOnly && !f.ForHub {
			targets = append(targets, sub)
		}
	}
	h.mu.RUnlock()
	for _, sub := range targets {
		sub.end("events of host " + hostID + " were missed")
	}
}

// PublishHint broadcasts a HintEvent wrapped in a RealtimeEvent.
func (h *EventPubSub) PublishHint(hint protocol.HintEvent) {
	if hint.Timestamp.IsZero() {
		hint.Timestamp = time.Now().UTC()
	}
	cp := hint
	h.Publish(protocol.RealtimeEvent{
		Type: protocol.RealtimeHint,
		Hint: &cp,
	})
}

// PublishDelta broadcasts a DeltaEvent wrapped in a RealtimeEvent.
func (h *EventPubSub) PublishDelta(delta protocol.DeltaEvent) {
	if delta.Timestamp.IsZero() {
		delta.Timestamp = time.Now().UTC()
	}
	cp := delta
	h.Publish(protocol.RealtimeEvent{
		Type:  protocol.RealtimeDelta,
		Delta: &cp,
	})
}

// Subscribe creates a live subscription starting from now (no snapshot).
func (h *EventPubSub) Subscribe(filter EventFilter) *EventSubscription {
	sub := h.registerSubscriber(filter)
	if sub.closed.Load() {
		return sub
	}
	go sub.runCoalescer(0, nil, h.coalesceWindow)
	return sub
}

// SnapshotLoader reads the current SQLite highWaterSeq and any initial snapshot
// or replay events that must be emitted before live events > highWaterSeq.
type SnapshotLoader func(ctx context.Context) (highWaterSeq int64, replay []protocol.RealtimeEvent, err error)

// SubscribeBeforeSnapshot implements T3 Code's race-free subscription pattern:
//  1. Registers the subscriber on the live EventPubSub BEFORE loading SQLite.
//  2. Executes snapshotFn to read the SQLite projection / bounded replay log
//     along with its highWaterSeq.
//  3. Emits all replay events first, then drains live events strictly greater
//     than highWaterSeq through the 50ms live coalescer.
func (h *EventPubSub) SubscribeBeforeSnapshot(ctx context.Context, filter EventFilter, loader SnapshotLoader) (*EventSubscription, error) {
	// Step 1: Subscribe BEFORE reading SQLite so no committed event can slip
	// between the snapshot read and live tail registration.
	sub := h.registerSubscriber(filter)
	if sub.closed.Load() {
		return sub, nil
	}

	// Step 2: Load snapshot / replay from SQLite reader pool.
	var highWater int64
	var replay []protocol.RealtimeEvent
	if loader != nil {
		var err error
		highWater, replay, err = loader(ctx)
		if err != nil {
			sub.Close()
			return nil, err
		}
	}

	// Step 3: Start delivery + 50ms coalescer goroutine.
	go sub.runCoalescer(highWater, replay, h.coalesceWindow)
	return sub, nil
}

// SubscriberCount returns the number of active subscribers.
func (h *EventPubSub) SubscriberCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.subs)
}

// Close closes all active subscriptions.
func (h *EventPubSub) Close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	subs := make([]*EventSubscription, 0, len(h.subs))
	for _, s := range h.subs {
		subs = append(subs, s)
	}
	if h.forHubs != nil {
		subs = append(subs, h.forHubs)
	}
	h.subs = make(map[uint64]*EventSubscription)
	h.mu.Unlock()

	for _, s := range subs {
		s.closeOnce.Do(func() {
			s.closed.Store(true)
			close(s.doneCh)
		})
	}
}

func (h *EventPubSub) registerSubscriber(filter EventFilter) *EventSubscription {
	h.mu.Lock()
	defer h.mu.Unlock()
	if filter.ForHub && !h.closed {
		h.startMergingForHubsLocked()
	}
	h.nextID++
	sub := h.newSubscription(h.nextID, filter)
	if h.closed {
		sub.closeOnce.Do(func() {
			sub.closed.Store(true)
			close(sub.doneCh)
			close(sub.outCh)
		})
		return sub
	}
	h.subs[sub.id] = sub
	return sub
}

func (h *EventPubSub) newSubscription(id uint64, filter EventFilter) *EventSubscription {
	return &EventSubscription{
		id:     id,
		hub:    h,
		filter: filter,
		rawCh:  make(chan protocol.RealtimeEvent, defaultSubBuffer),
		outCh:  make(chan protocol.RealtimeEvent, defaultSubBuffer),
		doneCh: make(chan struct{}),
	}
}

func (h *EventPubSub) removeSubscriber(id uint64) {
	h.mu.Lock()
	delete(h.subs, id)
	h.mu.Unlock()
}

// eventSeq returns the persisted event sequence number for deduplication
// against highWaterSeq (0 for ephemeral in-memory streaming deltas).
func eventSeq(ev protocol.RealtimeEvent) int64 {
	if ev.Type == protocol.RealtimeHint && ev.Hint != nil {
		return ev.Hint.Seq
	}
	if ev.Type == protocol.RealtimeDelta && ev.Delta != nil {
		return ev.Delta.Seq
	}
	return 0
}

type coalesceKey struct {
	kind      protocol.DeltaKind
	threadID  string
	messageID string
	itemID    string
	index     int
}

func coalesceKeyFor(ev protocol.RealtimeEvent) (coalesceKey, bool) {
	if ev.Type != protocol.RealtimeDelta || ev.Delta == nil {
		return coalesceKey{}, false
	}
	d := ev.Delta
	switch d.Kind {
	case protocol.DeltaTextDelta:
		if d.Text == nil || d.Text.Done {
			return coalesceKey{}, false
		}
		return coalesceKey{
			kind:      d.Kind,
			threadID:  d.ThreadID,
			messageID: d.Text.MessageID,
			index:     d.Text.Index,
		}, true
	case protocol.DeltaReasoningDelta:
		if d.Reasoning == nil || d.Reasoning.Done {
			return coalesceKey{}, false
		}
		return coalesceKey{
			kind:      d.Kind,
			threadID:  d.ThreadID,
			messageID: d.Reasoning.MessageID,
			index:     d.Reasoning.Index,
		}, true
	case protocol.DeltaToolActivity:
		if d.ToolActivity == nil {
			return coalesceKey{}, false
		}
		if d.ToolActivity.Phase != protocol.TurnPhaseRunning && d.ToolActivity.Phase != protocol.TurnPhaseForming {
			return coalesceKey{}, false
		}
		return coalesceKey{
			kind:     d.Kind,
			threadID: d.ThreadID,
			itemID:   d.ToolActivity.ItemID,
		}, true
	default:
		return coalesceKey{}, false
	}
}

// continues reports whether the text of next starts where that of ev ends.
// Copies of the same text can arrive in different pieces from other hubs.
func continues(ev, next protocol.RealtimeEvent) bool {
	var text string
	var from, to *int
	if a, b := ev.Delta.Text, next.Delta.Text; a != nil && b != nil {
		text, from, to = a.Delta, a.Offset, b.Offset
	} else if a, b := ev.Delta.Reasoning, next.Delta.Reasoning; a != nil && b != nil {
		text, from, to = a.Delta, a.Offset, b.Offset
		if a.Thought != nil && b.Thought != nil && *a.Thought != *b.Thought {
			return false // The next one starts a block.
		}
	}
	return from == nil || to == nil || *from+len(text) == *to
}

func mergeCoalescedEvent(existing, incoming protocol.RealtimeEvent) protocol.RealtimeEvent {
	out := existing
	if existing.Delta == nil || incoming.Delta == nil {
		return incoming
	}
	d := *existing.Delta
	in := incoming.Delta
	d.Timestamp = in.Timestamp
	if in.Seq > d.Seq {
		d.Seq = in.Seq
	}

	switch d.Kind {
	case protocol.DeltaTextDelta:
		if d.Text != nil && in.Text != nil {
			td := *d.Text
			td.Delta += in.Text.Delta
			td.Done = td.Done || in.Text.Done
			d.Text = &td
		}
	case protocol.DeltaReasoningDelta:
		if d.Reasoning != nil && in.Reasoning != nil {
			rd := *d.Reasoning
			rd.Delta += in.Reasoning.Delta
			rd.Done = rd.Done || in.Reasoning.Done
			d.Reasoning = &rd
		}
	case protocol.DeltaToolActivity:
		if d.ToolActivity != nil && in.ToolActivity != nil {
			ta := *in.ToolActivity
			if ta.Title == "" {
				ta.Title = d.ToolActivity.Title
			}
			if ta.ToolName == "" {
				ta.ToolName = d.ToolActivity.ToolName
			}
			if ta.Input == "" {
				ta.Input = d.ToolActivity.Input
			}
			if ta.Preview == "" {
				ta.Preview = d.ToolActivity.Preview
			}
			if len(ta.TouchedPath) == 0 {
				ta.TouchedPath = d.ToolActivity.TouchedPath
			}
			d.ToolActivity = &ta
		}
	}
	out.Delta = &d
	return out
}

func (s *EventSubscription) runCoalescer(highWaterSeq int64, replay []protocol.RealtimeEvent, window time.Duration) {
	defer close(s.outCh)

	emit := func(ev protocol.RealtimeEvent) bool {
		select {
		case s.outCh <- ev:
			return true
		case <-s.doneCh:
			return false
		}
	}

	// Emit snapshot / replay items first, synchronously in order.
	for _, ev := range replay {
		if !emit(ev) {
			return
		}
	}

	var (
		order   []coalesceKey
		pending = make(map[coalesceKey]protocol.RealtimeEvent)
		count   int
		timer   *time.Timer
		timerCh <-chan time.Time
	)

	stopTimer := func() {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timerCh = nil
		}
	}

	flush := func() bool {
		stopTimer()
		if len(order) == 0 {
			return true
		}
		for _, k := range order {
			if ev, ok := pending[k]; ok {
				if !emit(ev) {
					return false
				}
			}
		}
		order = order[:0]
		clear(pending)
		count = 0
		return true
	}

	defer stopTimer()

	for {
		select {
		case <-s.doneCh:
			return

		case <-timerCh:
			if !flush() {
				return
			}

		case ev, ok := <-s.rawCh:
			if !ok {
				flush()
				return
			}
			// Deduplicate persisted events already covered by the SQLite snapshot.
			if seq := eventSeq(ev); seq > 0 && seq <= highWaterSeq {
				continue
			}

			key, ok := coalesceKeyFor(ev)
			if !ok || s.filter.ForHub { // for a hub, startMergingForHubsLocked did it
				// Non-coalescible lifecycle event: flush pending coalesced deltas
				// in insertion order immediately so ordering is strictly preserved.
				if !flush() {
					return
				}
				if !emit(ev) {
					return
				}
				continue
			}

			existing, exists := pending[key]
			if exists && !continues(existing, ev) {
				if !flush() {
					return
				}
				exists = false
			}
			if exists {
				pending[key] = mergeCoalescedEvent(existing, ev)
			} else {
				order = append(order, key)
				pending[key] = ev
			}
			count++

			if count >= DefaultCoalesceMaxPending {
				if !flush() {
					return
				}
				continue
			}

			if timerCh == nil {
				if timer == nil {
					timer = time.NewTimer(window)
				} else {
					timer.Reset(window)
				}
				timerCh = timer.C
			}
		}
	}
}

// --- CommandOutputHub (SQLite Event-Store Bypass) ---

type commandKey struct {
	threadID string
	itemID   string
}

type commandOutputBuffer struct {
	key       commandKey
	stream    string
	buf       []byte
	baseOff   int64 // total bytes trimmed from front
	totalOff  int64 // total bytes appended
	truncated bool
	finished  bool
	exitCode  *int
	updatedAt time.Time

	subs map[uint64]*CommandOutputSubscription
}

// CommandOutputSubscription streams live raw stdout/stderr frames for one
// expanded tool command item, coalesced at 100ms with 16 KiB tail-replace.
type CommandOutputSubscription struct {
	id    uint64
	hub   *CommandOutputHub
	key   commandKey
	outCh chan protocol.CommandOutputDelta

	mu       sync.Mutex
	pending  strings.Builder
	stream   string
	offset   int64
	hasStart bool
	replace  bool
	trunc    bool
	finished bool
	exitCode *int
	notifyCh chan struct{}
	doneCh   chan struct{}

	closeOnce sync.Once
	closed    atomic.Bool
}

// Events returns the read-only channel of coalesced CommandOutputDelta frames.
func (s *CommandOutputSubscription) Events() <-chan protocol.CommandOutputDelta {
	return s.outCh
}

// Close detaches this subscriber from CommandOutputHub.
func (s *CommandOutputSubscription) Close() {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		s.hub.removeSubscriber(s.key, s.id)
		close(s.doneCh)
	})
}

func (s *CommandOutputSubscription) signal() {
	select {
	case s.notifyCh <- struct{}{}:
	default:
	}
}

// CommandOutputHub maintains bounded in-memory stdout/stderr tails for live
// and recently finished tool commands, bypassing SQLite completely.
type CommandOutputHub struct {
	mu               sync.Mutex
	nextSubID        uint64
	live             map[commandKey]*commandOutputBuffer
	liveOrder        []commandKey
	finished         map[commandKey]*commandOutputBuffer
	finishedOrder    []commandKey
	coalesceInterval time.Duration
	tailReplaceBytes int
	maxTailBytes     int
	closed           bool
}

// NewCommandOutputHub creates a CommandOutputHub with T3 Code's tuned defaults:
// 64 live commands, 16 finished commands, 100ms coalescing, 16 KiB tail-replace.
func NewCommandOutputHub() *CommandOutputHub {
	return &CommandOutputHub{
		live:             make(map[commandKey]*commandOutputBuffer),
		finished:         make(map[commandKey]*commandOutputBuffer),
		coalesceInterval: CommandCoalesceInterval,
		tailReplaceBytes: CommandTailReplaceBytes,
		maxTailBytes:     CommandMaxTailBytes,
	}
}

// Append ingests a live stdout/stderr chunk for (threadID, itemID), updating
// the bounded in-memory tail and notifying active expanded subscribers.
func (h *CommandOutputHub) Append(threadID, itemID, stream, chunk string, offset int64, finished bool, exitCode *int) {
	if threadID == "" || itemID == "" {
		return
	}
	if stream == "" {
		stream = "combined"
	}
	key := commandKey{threadID: threadID, itemID: itemID}

	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}

	entry, ok := h.live[key]
	if !ok {
		if fin, fok := h.finished[key]; fok {
			entry = fin
			delete(h.finished, key)
			h.finishedOrder = removeCommandKey(h.finishedOrder, key)
			h.live[key] = entry
			h.liveOrder = append(h.liveOrder, key)
		} else {
			entry = &commandOutputBuffer{
				key:       key,
				stream:    stream,
				subs:      make(map[uint64]*CommandOutputSubscription),
				updatedAt: time.Now().UTC(),
			}
			h.live[key] = entry
			h.liveOrder = append(h.liveOrder, key)
			h.evictLiveLocked()
		}
	}

	entry.stream = stream
	entry.updatedAt = time.Now().UTC()

	chunkStart := entry.totalOff
	if offset > chunkStart {
		chunkStart = offset
	}
	if len(chunk) > 0 {
		entry.buf = append(entry.buf, chunk...)
		entry.totalOff += int64(len(chunk))
		if len(entry.buf) > h.maxTailBytes {
			trim := len(entry.buf) - h.maxTailBytes
			copy(entry.buf, entry.buf[trim:])
			entry.buf = entry.buf[:h.maxTailBytes]
			entry.baseOff += int64(trim)
			entry.truncated = true
		}
	}

	if finished {
		entry.finished = true
		if exitCode != nil {
			code := *exitCode
			entry.exitCode = &code
		}
		h.moveToFinishedLocked(key, entry)
	}

	// Copy tail snapshot in case any subscriber crosses the 16 KiB tail-replace threshold.
	tailSnapshot := string(entry.buf)
	tailBase := entry.baseOff
	tailTrunc := entry.truncated
	entryFinished := entry.finished
	var codeCopy *int
	if entry.exitCode != nil {
		c := *entry.exitCode
		codeCopy = &c
	}

	subs := make([]*CommandOutputSubscription, 0, len(entry.subs))
	for _, sub := range entry.subs {
		subs = append(subs, sub)
	}
	h.mu.Unlock()

	for _, sub := range subs {
		if sub.closed.Load() {
			continue
		}
		sub.mu.Lock()
		sub.stream = stream
		if !sub.hasStart {
			sub.offset = chunkStart
			sub.hasStart = true
		}
		if len(chunk) > 0 {
			if sub.pending.Len()+len(chunk) > h.tailReplaceBytes {
				// Subscriber accumulated > 16 KiB unconsumed: switch to tail-replace frame.
				sub.pending.Reset()
				tail := tailSnapshot
				if len(tail) > h.tailReplaceBytes {
					trim := len(tail) - h.tailReplaceBytes
					tail = tail[trim:]
					sub.offset = tailBase + int64(trim)
				} else {
					sub.offset = tailBase
				}
				sub.pending.WriteString(tail)
				sub.replace = true
				sub.trunc = true
			} else {
				sub.pending.WriteString(chunk)
				if tailTrunc {
					sub.trunc = true
				}
			}
		}
		if entryFinished {
			sub.finished = true
			sub.exitCode = codeCopy
		}
		sub.mu.Unlock()
		sub.signal()
	}
}

// Finish marks a command output buffer as finished and notifies subscribers.
func (h *CommandOutputHub) Finish(threadID, itemID string, exitCode *int) {
	h.Append(threadID, itemID, "", "", 0, true, exitCode)
}

// Tail returns the currently buffered in-memory tail for (threadID, itemID).
func (h *CommandOutputHub) Tail(threadID, itemID string) (string, bool, bool) {
	key := commandKey{threadID: threadID, itemID: itemID}
	h.mu.Lock()
	defer h.mu.Unlock()
	if e, ok := h.live[key]; ok {
		return string(e.buf), e.truncated, e.finished
	}
	if e, ok := h.finished[key]; ok {
		return string(e.buf), e.truncated, e.finished
	}
	return "", false, false
}

// LiveCount returns the number of currently live command buffers.
func (h *CommandOutputHub) LiveCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.live)
}

// FinishedCount returns the number of retained finished command buffers.
func (h *CommandOutputHub) FinishedCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.finished)
}

// Subscribe attaches a live subscriber to (threadID, itemID). If output has
// already been captured in memory, an initial frame is queued immediately.
func (h *CommandOutputHub) Subscribe(threadID, itemID string) *CommandOutputSubscription {
	key := commandKey{threadID: threadID, itemID: itemID}

	h.mu.Lock()
	h.nextSubID++
	sub := &CommandOutputSubscription{
		id:       h.nextSubID,
		hub:      h,
		key:      key,
		outCh:    make(chan protocol.CommandOutputDelta, 64),
		notifyCh: make(chan struct{}, 1),
		doneCh:   make(chan struct{}),
	}

	if h.closed {
		sub.closeOnce.Do(func() {
			sub.closed.Store(true)
			close(sub.doneCh)
			close(sub.outCh)
		})
		h.mu.Unlock()
		return sub
	}

	var entry *commandOutputBuffer
	if e, ok := h.live[key]; ok {
		entry = e
	} else if e, ok := h.finished[key]; ok {
		entry = e
	} else {
		entry = &commandOutputBuffer{
			key:       key,
			stream:    "combined",
			subs:      make(map[uint64]*CommandOutputSubscription),
			updatedAt: time.Now().UTC(),
		}
		h.live[key] = entry
		h.liveOrder = append(h.liveOrder, key)
		h.evictLiveLocked()
	}

	entry.subs[sub.id] = sub

	// Seed initial buffered tail if any data or finished state exists.
	if len(entry.buf) > 0 || entry.finished {
		tail := string(entry.buf)
		off := entry.baseOff
		replace := entry.truncated
		trunc := entry.truncated
		if len(tail) > h.tailReplaceBytes {
			trim := len(tail) - h.tailReplaceBytes
			tail = tail[trim:]
			off += int64(trim)
			replace = true
			trunc = true
		}
		sub.stream = entry.stream
		sub.offset = off
		sub.hasStart = true
		sub.pending.WriteString(tail)
		sub.replace = replace
		sub.trunc = trunc
		sub.finished = entry.finished
		if entry.exitCode != nil {
			c := *entry.exitCode
			sub.exitCode = &c
		}
		sub.signal()
	}
	interval := h.coalesceInterval
	h.mu.Unlock()

	go sub.runPump(interval)
	return sub
}

func (s *CommandOutputSubscription) runPump(interval time.Duration) {
	defer close(s.outCh)

	var (
		timer   *time.Timer
		timerCh <-chan time.Time
	)
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()

	flush := func() (done bool) {
		if timer != nil {
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			timerCh = nil
		}

		s.mu.Lock()
		chunk := s.pending.String()
		s.pending.Reset()
		frame := protocol.CommandOutputDelta{
			ItemID:    s.key.itemID,
			Stream:    s.stream,
			Chunk:     chunk,
			Offset:    s.offset,
			Replace:   s.replace,
			Truncated: s.trunc,
			Finished:  s.finished,
			ExitCode:  s.exitCode,
		}
		s.offset += int64(len(chunk))
		s.replace = false
		s.trunc = false
		finished := s.finished
		s.mu.Unlock()

		if frame.Chunk == "" && !frame.Finished {
			return false
		}

		select {
		case s.outCh <- frame:
		case <-s.doneCh:
			return true
		}
		return finished
	}

	for {
		select {
		case <-s.doneCh:
			return

		case <-s.notifyCh:
			s.mu.Lock()
			immediate := s.finished || s.replace
			s.mu.Unlock()
			if immediate {
				if flush() {
					return
				}
				continue
			}
			if timerCh == nil {
				if timer == nil {
					timer = time.NewTimer(interval)
				} else {
					timer.Reset(interval)
				}
				timerCh = timer.C
			}

		case <-timerCh:
			if flush() {
				return
			}
		}
	}
}

func (h *CommandOutputHub) removeSubscriber(key commandKey, subID uint64) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if e, ok := h.live[key]; ok {
		delete(e.subs, subID)
	}
	if e, ok := h.finished[key]; ok {
		delete(e.subs, subID)
	}
}

func (h *CommandOutputHub) evictLiveLocked() {
	for len(h.liveOrder) > MaxLiveCommands {
		oldest := h.liveOrder[0]
		h.liveOrder = h.liveOrder[1:]
		if e, ok := h.live[oldest]; ok {
			delete(h.live, oldest)
			for _, sub := range e.subs {
				sub.closeOnce.Do(func() {
					sub.closed.Store(true)
					close(sub.doneCh)
				})
			}
		}
	}
}

func (h *CommandOutputHub) moveToFinishedLocked(key commandKey, entry *commandOutputBuffer) {
	delete(h.live, key)
	h.liveOrder = removeCommandKey(h.liveOrder, key)

	h.finished[key] = entry
	h.finishedOrder = append(removeCommandKey(h.finishedOrder, key), key)
	for len(h.finishedOrder) > MaxFinishedCommands {
		oldest := h.finishedOrder[0]
		h.finishedOrder = h.finishedOrder[1:]
		if e, ok := h.finished[oldest]; ok {
			delete(h.finished, oldest)
			for _, sub := range e.subs {
				sub.closeOnce.Do(func() {
					sub.closed.Store(true)
					close(sub.doneCh)
				})
			}
		}
	}
}

func removeCommandKey(list []commandKey, key commandKey) []commandKey {
	for i, k := range list {
		if k == key {
			return append(list[:i], list[i+1:]...)
		}
	}
	return list
}

// Close shuts down the hub and closes all active command output subscriptions.
func (h *CommandOutputHub) Close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	var subs []*CommandOutputSubscription
	for _, e := range h.live {
		for _, s := range e.subs {
			subs = append(subs, s)
		}
	}
	for _, e := range h.finished {
		for _, s := range e.subs {
			subs = append(subs, s)
		}
	}
	h.live = make(map[commandKey]*commandOutputBuffer)
	h.liveOrder = nil
	h.finished = make(map[commandKey]*commandOutputBuffer)
	h.finishedOrder = nil
	h.mu.Unlock()

	for _, s := range subs {
		s.closeOnce.Do(func() {
			s.closed.Store(true)
			close(s.doneCh)
		})
	}
}
