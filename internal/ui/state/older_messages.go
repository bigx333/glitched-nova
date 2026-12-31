package state

import (
	"context"
	"errors"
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
	params := protocol.MessageListParams{ThreadID: threadID, BeforeID: msgs[0].ID, Limit: olderMessagesPage}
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
