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

type threadSignals struct {
	messages, rows *ui.Signal[uint64]
	split          replySplit
}

func (s *AppState) ensureThreadSignals(threadID string) *threadSignals {
	s.sigMu.Lock()
	if s.threadMsgSigs == nil {
		s.threadMsgSigs = make(map[string]*threadSignals)
	}
	sig := s.threadMsgSigs[threadID]
	if sig == nil {
		sig = &threadSignals{messages: ui.NewSignal(uint64(0)), rows: ui.NewSignal(uint64(0))}
		s.threadMsgSigs[threadID] = sig
	}
	s.sigMu.Unlock()
	return sig
}

// TrackThreadRows follows the same changes as TrackThreadMessages except
// more text in an existing part of a streaming reply. Use it to build the
// list, and TrackThreadMessages to read the text of a row.
func (s *AppState) TrackThreadRows(threadID string) uint64 {
	if s == nil || threadID == "" {
		return s.Track(DomainMessages)
	}
	return s.ensureThreadSignals(threadID).rows.Get()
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
	return s.ensureThreadSignals(threadID).messages.Get()
}

// TouchThreadMessages bumps subscribers watching threadID's messages (plus any
// TrackAll listeners) without waking views of unrelated threads.
func (s *AppState) TouchThreadMessages(threadID string) {
	s.touchThreadMessages(threadID, true)
}

func (s *AppState) touchThreadMessages(threadID string, rows bool) {
	if s == nil {
		return
	}
	if threadID == "" {
		s.Touch(DomainMessages)
		return
	}
	s.sigMu.Lock()
	rev := s.revSig
	sig := s.threadMsgSigs[threadID]
	s.sigMu.Unlock()

	if sig != nil {
		if rows {
			sig.rows.Set(sig.rows.Peek() + 1)
		}
		sig.messages.Set(sig.messages.Peek() + 1)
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
	var threadSigs []*ui.Signal[uint64]
	if touchAllThreadMsgs && len(s.threadMsgSigs) > 0 {
		threadSigs = make([]*ui.Signal[uint64], 0, 2*len(s.threadMsgSigs))
		for _, sig := range s.threadMsgSigs {
			threadSigs = append(threadSigs, sig.rows, sig.messages)
		}
	}
	s.sigMu.Unlock()

	for i := range n {
		targets[i].Set(targets[i].Peek() + 1)
	}
	for _, sig := range threadSigs {
		sig.Set(sig.Peek() + 1)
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
	var threadSigs []*ui.Signal[uint64]
	if len(s.threadMsgSigs) > 0 {
		threadSigs = make([]*ui.Signal[uint64], 0, 2*len(s.threadMsgSigs))
		for _, sig := range s.threadMsgSigs {
			threadSigs = append(threadSigs, sig.rows, sig.messages)
		}
	}
	s.sigMu.Unlock()

	for _, sig := range sigs {
		if sig != nil {
			sig.Set(sig.Peek() + 1)
		}
	}
	for _, sig := range threadSigs {
		sig.Set(sig.Peek() + 1)
	}
	if rev != nil {
		rev.Set(rev.Peek() + 1)
	}
}
