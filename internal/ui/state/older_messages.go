package state

import (
	"context"
	"errors"
	"slices"
	"time"

	"glitched-nova/internal/protocol"
)

const olderMessagesPage = 200

// Why there are no earlier messages to read for now, though the chat has some.
var (
	ErrOlderMessagesOffline = errors.New("Reconnect to load earlier messages.")
	ErrOlderMessagesAsleep  = errors.New("The hub's copy of this chat has no earlier messages. The rest is on its machine.")
)

// LoadOlderMessages reads the messages before the oldest loaded one and adds
// them. While the thread's machine sleeps or the hub is away it reads the
// copies there are. loading tells when a read begins and ends. done gets the
// page that was added, or nil and the error, or nil twice if the page is of no use
// any more, as the chat has moved on or its machine is back meanwhile.
func (s *AppState) LoadOlderMessages(threadID string, loading func(bool), done func(page *protocol.MessageListResult, err error)) {
	msgs := s.ActiveMessages[threadID]
	if len(msgs) == 0 || s.Backend == nil {
		return
	}
	params := protocol.MessageListParams{ThreadID: threadID, BeforeID: msgs[0].ID, BeforeRunID: msgs[0].RunID, Limit: olderMessagesPage, PageTurnItems: true}
	for _, gap := range s.EarlierSteps[threadID] {
		if gap.RunID != "" && gap.RunID == msgs[0].RunID {
			// Keep the original window even if the chat has grown.
			if gap.BeforeID == "" && gap.ThroughID == "" {
				gap.Limit = len(msgs)
			}
			params.ExtendSteps = &gap
			break
		}
	}
	epoch, stream := s.HubEpoch(), s.ThreadStreamSeq(threadID)
	copyOnly := func() bool {
		return s.Connection != ConnConnected || s.ThreadSandboxStatus(threadID).DeferReads
	}
	finish := func(page protocol.MessageListResult, err error) {
		if err == nil && page.Cached && len(page.Messages) == 0 {
			err = ErrOlderMessagesAsleep // and not the start of the chat
		}
		now := s.ActiveMessages[threadID]
		switch {
		case s.HubEpoch() != epoch || len(now) == 0 || now[0].ID != params.BeforeID:
			done(nil, nil) // The chat has caught up, and no longer goes back that far.
		case !copyOnly() && (params.CacheOnly || page.Cached && s.ThreadStreamSeq(threadID) != stream):
			done(nil, nil) // The machine is back meanwhile, and has all of the chat.
		case err != nil:
			done(nil, err)
		default:
			s.MergeOlderPage(threadID, page)
			done(&page, nil)
		}
	}
	read := s.Backend.ListMessages
	if copyOnly() {
		cache, ok := s.Backend.(LocalHistoryCache)
		if !ok {
			return
		}
		if cached, hit := cache.LoadCachedMessages(params); hit && len(cached.Messages) > 0 {
			finish(cached, nil)
			return
		}
		if s.Connection != ConnConnected {
			done(nil, ErrOlderMessagesOffline)
			return
		}
		params.CacheOnly = true
		read = cache.FetchHubCachedMessages
	}
	loading(true)
	var page protocol.MessageListResult
	s.RunBackend(20*time.Second, func(ctx context.Context) error {
		res, err := read(ctx, params)
		page = res
		return err
	}, func(err error) {
		loading(false)
		finish(page, err)
	})
}

func (s *AppState) stepWindow(threadID string, cursor protocol.TurnItemCursor) protocol.MessageListParams {
	p := protocol.MessageListParams{ThreadID: threadID, PageTurnItems: true, BeforeID: cursor.BeforeID, Limit: cursor.Limit}
	// A refresh is an ordinary message read. Express an inclusive
	// step boundary as the message immediately after it, if any.
	msgs := s.ActiveMessages[threadID]
	for i, m := range msgs {
		if p.BeforeID != "" && m.ID == p.BeforeID ||
			cursor.ThroughID != "" && i > 0 && msgs[i-1].ID == cursor.ThroughID {
			p.BeforeID, p.BeforeRunID = m.ID, m.RunID
			break
		}
	}
	return p
}

// stepLoad is a read of earlier steps: under way, or why it failed.
type stepLoad struct {
	busy   bool
	failed string
	stream uint64 // ThreadStreamSeq as it failed: after a break it may work
}

// EarlierItemsLoad says whether the steps before the gap that starts with
// firstID are on their way, or why the last read of them failed. It goes with
// DomainMessages and DomainConnection.
func (s *AppState) EarlierItemsLoad(threadID, firstID string) (busy bool, failed string) {
	l := s.stepLoads[[2]string{threadID, firstID}]
	if l.failed != "" && l.stream != s.ThreadStreamSeq(threadID) {
		l.failed = ""
	}
	return l.busy, l.failed
}

// CanLoadEarlierItems reports whether there is a hub to ask for them.
func (s *AppState) CanLoadEarlierItems() bool { return s.Backend != nil && !s.hubAway() }

// LoadEarlierItems prepends the preceding steps of just this run: those before
// the gap that starts with firstID. Neither the message cursor nor the queue is
// part of the reply. added runs as they are here, before they show.
func (s *AppState) LoadEarlierItems(threadID, firstID string, added func()) {
	key := [2]string{threadID, firstID}
	at := slices.IndexFunc(s.EarlierSteps[threadID], func(g protocol.EarlierItems) bool { return g.FirstID == firstID })
	if at < 0 || s.stepLoads[key].busy || !s.CanLoadEarlierItems() {
		return
	}
	if s.stepLoads == nil {
		s.stepLoads = map[[2]string]stepLoad{}
	}
	s.stepLoads[key] = stepLoad{busy: true}
	s.Touch(DomainMessages)
	epoch, cursor := s.HubEpoch(), s.EarlierSteps[threadID][at].TurnItemCursor
	hub, read := s.PinHub(), s.StartMessageRead(threadID)
	p := s.stepWindow(threadID, cursor)
	p.BeforeItems, p.CacheOnly = &cursor, s.ThreadSandboxStatus(threadID).DeferReads
	var page protocol.MessageListResult
	s.RunBackend(20*time.Second, func(ctx context.Context) error {
		var err error
		page, err = hub.ListMessages(ctx, p)
		return err
	}, func(err error) {
		if s.HubEpoch() != epoch {
			return // Its loads are forgotten.
		}
		delete(s.stepLoads, key)
		s.Touch(DomainMessages)
		gaps := s.EarlierSteps[threadID]
		i := slices.IndexFunc(gaps, func(g protocol.EarlierItems) bool { return g.TurnItemCursor == cursor })
		if i < 0 || read.Age(page) != PageCurrent {
			return
		}
		if err == nil && !gaps[i].AdvancedBy(page) {
			err = errors.New("Reload the chat to try again.")
		}
		if err != nil {
			s.stepLoads[key] = stepLoad{failed: err.Error(), stream: s.ThreadStreamSeq(threadID)}
			return
		}
		s.mergeOlderSteps(threadID, page)
		if added != nil {
			added()
		}
	})
}

// Coalesce updates that arrive during a read, including one final read
// for changes made while the first reply was already on its way.
func (s *AppState) refreshSteps(threadID string, cursor protocol.TurnItemCursor) {
	if _, busy := s.refreshingSteps[cursor]; busy {
		s.refreshingSteps[cursor] = true
		return
	}
	if s.refreshingSteps == nil {
		s.refreshingSteps = make(map[protocol.TurnItemCursor]bool)
	}
	s.refreshingSteps[cursor] = false
	hub, read := s.PinHub(), s.StartMessageRead(threadID)
	p := s.stepWindow(threadID, cursor)
	var page protocol.MessageListResult
	s.RunBackend(20*time.Second, func(ctx context.Context) error {
		var err error
		page, err = hub.ListMessages(ctx, p)
		return err
	}, func(err error) {
		again := s.refreshingSteps[cursor]
		delete(s.refreshingSteps, cursor)
		if err != nil || page.Unchanged || read.Age(page) != PageCurrent {
			return
		}
		if p.BeforeID == "" {
			read.Apply(page)
		} else {
			gaps := s.EarlierSteps[threadID]
			i := slices.IndexFunc(gaps, func(g protocol.EarlierItems) bool { return g.TurnItemCursor == cursor })
			if i < 0 {
				return
			}
			s.mergeOlderSteps(threadID, page)
			s.TouchThreadMessages(threadID)
		}
		if again {
			s.refreshSteps(threadID, cursor)
		}
	})
}
