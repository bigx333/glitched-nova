package state

import "glitched-nova/internal/protocol"

// messageSource is where the messages of a thread come from: a machine, for as
// long as its events come without a break. A thread gets a new one when that
// changes, as the sequence numbers may start anew then.
type messageSource struct {
	host   string
	stream uint64
	shown  int64 // HighSeq of the newest page here. For the UI thread.
	gone   bool  // The thread was removed.
}

// MessageRead is one read of a thread's latest messages. It knows what was
// asked, as reads can end in the wrong order, or after the thread has moved.
type MessageRead struct {
	s        *AppState
	threadID string
	epoch    uint64
	source   *messageSource // nil if that wasn't known
}

// PageAge says what a page that was read is good for.
type PageAge int

const (
	PageCurrent  PageAge = iota
	PageOld              // A newer one is here.
	PageObsolete         // It is from another hub, or from before a break. Read again.
	PageRemoved          // The thread was removed.
)

// StartMessageRead is called before the hub is asked, on the UI thread.
func (s *AppState) StartMessageRead(threadID string) MessageRead {
	return MessageRead{s, threadID, s.HubEpoch(), s.messageSource(threadID)}
}

// StartMessageReadAsync is StartMessageRead for any goroutine. What it knows of
// the source may lag behind. The page then counts as obsolete.
func (s *AppState) StartMessageReadAsync(threadID string) MessageRead {
	epoch := s.HubEpoch() // First: a switch in between makes the read obsolete.
	s.messageSourcesMu.Lock()
	defer s.messageSourcesMu.Unlock()
	return MessageRead{s, threadID, epoch, s.messageSources[threadID]}
}

// messageSource returns the source of a thread's messages. For a thread that no
// list has right now it is the last one known: that may be the mark of a removed
// thread, or nil if there was none.
func (s *AppState) messageSource(threadID string) *messageSource {
	listed, host := s.KnowsThread(threadID), s.threadHostID(threadID)
	s.messageSourcesMu.Lock()
	defer s.messageSourcesMu.Unlock()
	src := s.messageSources[threadID]
	if !listed {
		if src == nil || src.gone {
			return src
		}
		host = src.host
	}
	stream := s.EventStreamSeq + s.hostStreamSeq[host]
	if src != nil && !src.gone && src.host == host && src.stream == stream {
		return src
	}
	if s.messageSources == nil {
		s.messageSources = make(map[string]*messageSource)
	}
	src = &messageSource{host: host, stream: stream}
	s.messageSources[threadID] = src
	return src
}

// ThreadRemoved reports whether the thread was removed and isn't back, so that
// there is nothing to read of it.
func (s *AppState) ThreadRemoved(threadID string) bool {
	src := s.messageSource(threadID)
	return src != nil && src.gone
}

// endMessageReads has the reads under way of a removed thread bring nothing
// back.
func (s *AppState) endMessageReads(threadID string) {
	s.messageSourcesMu.Lock()
	defer s.messageSourcesMu.Unlock()
	if s.messageSources == nil {
		s.messageSources = make(map[string]*messageSource)
	}
	s.messageSources[threadID] = &messageSource{gone: true}
}

// Age compares the page that was read with what is here now.
func (r MessageRead) Age(res protocol.MessageListResult) PageAge {
	if r.epoch != r.s.HubEpoch() {
		return PageObsolete
	}
	now := r.s.messageSource(r.threadID)
	switch {
	case now != nil && now.gone:
		return PageRemoved
	case now == nil, r.source == nil && now.shown == 0:
		return PageCurrent // Nothing to compare it with.
	case r.source != now:
		return PageObsolete
	case !res.Cached && res.HighSeq > 0 && res.HighSeq < now.shown:
		return PageOld // A copy has no say in this, and always counts.
	}
	return PageCurrent
}

// Apply shows the page, if it is current.
func (r MessageRead) Apply(res protocol.MessageListResult) PageAge {
	age := r.Age(res)
	if age != PageCurrent {
		return age
	}
	if now := r.s.messageSource(r.threadID); now != nil && now == r.source && !res.Cached {
		now.shown = max(now.shown, res.HighSeq)
	}
	r.s.ApplyMessageList(r.threadID, res)
	return age
}
