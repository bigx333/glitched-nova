package state

import "github.com/egoist/mygo/ui"

// Domain identifies a reactive slice of AppState so retained UI views only
// re-run bindings, memos, Show/For blocks, or Dynamic sections that depend on
// the slice that actually changed.
type Domain uint8

const (
	DomainNav Domain = iota
	DomainSidebar
	DomainTheme
	DomainThreads
	DomainMessages
	DomainToasts
	DomainModal
	DomainPalette
	DomainConnection
	DomainData
	DomainTiles
	DomainArtifacts
	domainCount
)

func (s *AppState) ensureDomainSig(d Domain) *ui.Signal[uint64] {
	if int(d) >= int(domainCount) {
		return s.ensureRevSig()
	}
	s.sigMu.Lock()
	sig := s.domainSigs[d]
	if sig == nil {
		sig = ui.NewSignal(uint64(0))
		s.domainSigs[d] = sig
	}
	s.sigMu.Unlock()
	return sig
}

func (s *AppState) ensureRevSig() *ui.Signal[uint64] {
	s.sigMu.Lock()
	sig := s.revSig
	if sig == nil {
		sig = ui.NewSignal(uint64(0))
		s.revSig = sig
	}
	s.sigMu.Unlock()
	return sig
}

func (s *AppState) ensureWindWakeSig() *ui.Signal[uint64] {
	s.sigMu.Lock()
	sig := s.windWakeSig
	if sig == nil {
		sig = ui.NewSignal(s.WindWakeSeq)
		s.windWakeSig = sig
	}
	s.sigMu.Unlock()
	return sig
}

// threadSigs are the signals of a thread's messages: all wakes with anything
// about them, rows not with text that a reply gets while it streams in.
type threadSigs struct{ all, rows *ui.Signal[uint64] }

func (t *threadSigs) touch() {
	t.all.Set(t.all.Peek() + 1)
	t.rows.Set(t.rows.Peek() + 1)
}

func (s *AppState) ensureThreadSigs(threadID string) *threadSigs {
	s.sigMu.Lock()
	defer s.sigMu.Unlock()
	if s.threadMsgSigs == nil {
		s.threadMsgSigs = make(map[string]*threadSigs)
	}
	sigs := s.threadMsgSigs[threadID]
	if sigs == nil {
		sigs = &threadSigs{ui.NewSignal(uint64(0)), ui.NewSignal(uint64(0))}
		s.threadMsgSigs[threadID] = sigs
	}
	return sigs
}

// TrackThreadMessages subscribes the active MyGo reactive scope to message,
// turn-item, command-output, queue, and reply-action updates for threadID only,
// so streaming deltas in background crew threads do not wake this view.
// Calls to Touch(DomainMessages) and Notify() still wake every thread signal.
func (s *AppState) TrackThreadMessages(threadID string) uint64 {
	if s == nil {
		return 0
	}
	if threadID == "" {
		return s.Track(DomainMessages)
	}
	return s.ensureThreadSigs(threadID).all.Get()
}

// TrackThreadRows is TrackThreadMessages for what doesn't read the text of a
// reply that streams in, as which rows the chat has: more of that text doesn't
// wake it. What goes through all of a chat belongs here, as text comes many
// times a second.
func (s *AppState) TrackThreadRows(threadID string) uint64 {
	if s == nil {
		return 0
	}
	if threadID == "" {
		return s.Track(DomainMessages)
	}
	return s.ensureThreadSigs(threadID).rows.Get()
}

// TouchThreadMessages bumps subscribers watching threadID's messages (plus any
// TrackAll listeners) without waking views of unrelated threads.
func (s *AppState) TouchThreadMessages(threadID string) { s.touchThread(threadID, (*threadSigs).touch) }

// touchThreadText is TouchThreadMessages after a reply that streams in, and that
// has a row, got more text.
func (s *AppState) touchThreadText(threadID string) {
	s.touchThread(threadID, func(t *threadSigs) { t.all.Set(t.all.Peek() + 1) })
}

func (s *AppState) touchThread(threadID string, touch func(*threadSigs)) {
	if s == nil {
		return
	}
	if threadID == "" {
		s.Touch(DomainMessages)
		return
	}
	s.sigMu.Lock()
	rev := s.revSig
	sigs := s.threadMsgSigs[threadID]
	s.sigMu.Unlock()

	if sigs != nil {
		touch(sigs)
	}
	if rev != nil {
		rev.Set(rev.Peek() + 1)
	}
}

// TrackWindWake subscribes the active MyGo reactive scope to WakeWind and
// returns WindWakeSeq.
func (s *AppState) TrackWindWake() uint64 {
	if s == nil {
		return 0
	}
	return s.ensureWindWakeSig().Get()
}

// Track reads and subscribes the active MyGo reactive scope to each listed
// AppState domain and returns a monotonic revision token suitable for ui.DynamicOn.
func (s *AppState) Track(domains ...Domain) uint64 {
	if s == nil {
		return 0
	}
	if len(domains) == 0 {
		return s.TrackAll()
	}
	var sum uint64
	for _, d := range domains {
		sum += s.ensureDomainSig(d).Get()
	}
	return sum
}

// TrackAll subscribes the active MyGo reactive scope to any Touch or Notify call
// on AppState.
func (s *AppState) TrackAll() uint64 {
	if s == nil {
		return 0
	}
	return s.ensureRevSig().Get()
}

// Touch bumps any live subscribers of the named domains (and TrackAll listeners).
// Must be called from event handlers, Watch apply callbacks, Dispatch, or tests,
// never from a view body, Effect, memo, or style binding.
func (s *AppState) Touch(domains ...Domain) {
	if s == nil {
		return
	}
	s.sigMu.Lock()
	rev := s.revSig
	var targets [domainCount]*ui.Signal[uint64]
	n := 0
	touchAllThreadMsgs := false
	for _, d := range domains {
		if d == DomainMessages {
			touchAllThreadMsgs = true
		}
		if int(d) < int(domainCount) {
			if sig := s.domainSigs[d]; sig != nil {
				targets[n] = sig
				n++
			}
		}
	}
	var threads []*threadSigs
	if touchAllThreadMsgs && len(s.threadMsgSigs) > 0 {
		threads = make([]*threadSigs, 0, len(s.threadMsgSigs))
		for _, t := range s.threadMsgSigs {
			threads = append(threads, t)
		}
	}
	s.sigMu.Unlock()

	for i := range n {
		targets[i].Set(targets[i].Peek() + 1)
	}
	for _, t := range threads {
		t.touch()
	}
	if rev != nil {
		rev.Set(rev.Peek() + 1)
	}
}

// Notify wakes all active domain subscribers and TrackAll listeners on AppState.
// Must be called from event handlers, Dispatch, Watch apply, or tests.
func (s *AppState) Notify() {
	if s == nil {
		return
	}
	s.sigMu.Lock()
	rev := s.revSig
	sigs := s.domainSigs
	var threads []*threadSigs
	if len(s.threadMsgSigs) > 0 {
		threads = make([]*threadSigs, 0, len(s.threadMsgSigs))
		for _, t := range s.threadMsgSigs {
			threads = append(threads, t)
		}
	}
	s.sigMu.Unlock()

	for _, sig := range sigs {
		if sig != nil {
			sig.Set(sig.Peek() + 1)
		}
	}
	for _, t := range threads {
		t.touch()
	}
	if rev != nil {
		rev.Set(rev.Peek() + 1)
	}
}
