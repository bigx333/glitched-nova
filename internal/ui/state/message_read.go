package state

import "glitched-nova/internal/protocol"

// messageSource is where the messages of a thread come from: a machine, for as
// long as its events come without a break. A thread gets a new one when that
// changes, as the sequence numbers may start anew then.
type messageSource struct {
	host   string
	stream uint64
	shown  int64 // HighSeq of the newest page here. For the UI thread.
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

// messageSource returns the present source of a thread's messages, or nil if
// the thread isn't listed yet.
func (s *AppState) messageSource(threadID string) *messageSource {
	if !s.KnowsThread(threadID) {
		return nil
	}
	host, stream := s.threadHostID(threadID), s.ThreadStreamSeq(threadID)
	s.messageSourcesMu.Lock()
	defer s.messageSourcesMu.Unlock()
	if src := s.messageSources[threadID]; src != nil && src.host == host && src.stream == stream {
		return src
	}
	if s.messageSources == nil {
		s.messageSources = make(map[string]*messageSource)
	}
	src := &messageSource{host: host, stream: stream}
	s.messageSources[threadID] = src
	return src
}

func (s *AppState) forgetMessageSources(threadIDs ...string) {
	s.messageSourcesMu.Lock()
	defer s.messageSourcesMu.Unlock()
	if len(threadIDs) == 0 {
		s.messageSources = nil
	}
	for _, id := range threadIDs {
		delete(s.messageSources, id)
	}
}

// Age compares the page that was read with what is here now.
func (r MessageRead) Age(res protocol.MessageListResult) PageAge {
	if r.epoch != r.s.HubEpoch() {
		return PageObsolete
	}
	now := r.s.messageSource(r.threadID)
	switch {
	case now == nil:
		return PageCurrent
	case r.source == nil && now.shown == 0:
		return PageCurrent // Nothing to compare it with.
	case r.source != now:
		return PageObsolete
	case !res.Cached && res.HighSeq > 0 && res.HighSeq < now.shown && len(r.s.ActiveMessages[r.threadID]) > 0:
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
