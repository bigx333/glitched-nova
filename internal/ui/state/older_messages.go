package state

import (
	"context"
	"errors"
	"time"

	"glitched-nova/internal/protocol"
)

const olderMessagesPage = 200

// ErrOlderMessagesOffline says that earlier messages of a chat are only on the
// hub, which isn't connected.
var ErrOlderMessagesOffline = errors.New("Reconnect to load earlier messages.")

// LoadOlderMessages reads the messages before the oldest loaded one and adds
// them. While the thread's machine sleeps or the hub is away it reads the
// copies there are. loading tells when a read begins and ends. done gets the
// page that was added, or nil and the error, or nil twice if the chat has moved
// on meanwhile and the page no longer joins it.
func (s *AppState) LoadOlderMessages(threadID string, loading func(bool), done func(page *protocol.MessageListResult, err error)) {
	msgs := s.ActiveMessages[threadID]
	if len(msgs) == 0 || s.Backend == nil {
		return
	}
	params := protocol.MessageListParams{ThreadID: threadID, BeforeID: msgs[0].ID, Limit: olderMessagesPage}
	epoch := s.HubEpoch()
	add := func(page protocol.MessageListResult) {
		if now := s.ActiveMessages[threadID]; s.HubEpoch() != epoch || len(now) == 0 || now[0].ID != params.BeforeID {
			done(nil, nil) // The chat has caught up, and no longer goes back that far.
			return
		}
		s.MergeOlderPage(threadID, page)
		done(&page, nil)
	}
	read := s.Backend.ListMessages
	if s.Connection != ConnConnected || s.ThreadBoatStatus(threadID).DeferReads {
		cache, ok := s.Backend.(LocalHistoryCache)
		if !ok {
			return
		}
		if cached, hit := cache.LoadCachedMessages(params); hit && len(cached.Messages) > 0 {
			add(cached)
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
		if err != nil {
			done(nil, err)
			return
		}
		add(page)
	})
}
