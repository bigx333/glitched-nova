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
	params := protocol.MessageListParams{ThreadID: threadID, BeforeID: msgs[0].ID, Limit: olderMessagesPage, PageTurnItems: true}
	epoch, stream := s.HubEpoch(), s.ThreadStreamSeq(threadID)
	copyOnly := func() bool {
		return s.Connection != ConnConnected || s.ThreadBoatStatus(threadID).DeferReads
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

// LoadEarlierItems replaces just the requested interval. In particular this
// reply has no say in the message cursor, queue or live requests.
func (s *AppState) LoadEarlierItems(threadID string, gap protocol.EarlierItems, done func(bool)) {
	hub, read := s.PinHub(), s.StartMessageRead(threadID)
	p := protocol.MessageListParams{ThreadID: threadID, PageTurnItems: true, ItemRange: &gap.TurnItemRange,
		CacheOnly: s.ThreadBoatStatus(threadID).DeferReads}
	var page protocol.MessageListResult
	s.RunBackend(20*time.Second, func(ctx context.Context) error {
		var err error
		page, err = hub.ListMessages(ctx, p)
		return err
	}, func(err error) {
		items := s.ActiveTurnItems[threadID]
		i := slices.IndexFunc(items, func(it protocol.TurnItem) bool { return it.Earlier != nil && *it.Earlier == gap })
		if i < 0 || read.Age(page) != PageCurrent {
			done(false)
			return
		}
		// A stale copy or a hub that no longer supports ranges must not
		// erase the button or insert an unrelated message page.
		rows := page.TurnItems
		if err == nil && (len(rows) == 0 || rows[0].ID != gap.FirstID || rows[len(rows)-1].ID != gap.LastID || rows[0].Earlier != nil && rows[0].Earlier.Rows >= gap.Rows) {
			err = errors.New("Reload the chat to try again.")
		}
		if err != nil {
			s.PushToast(ToastError, "Earlier steps couldn't be loaded", err.Error())
			done(false)
			return
		}
		s.ActiveTurnItems[threadID] = slices.Delete(slices.Clone(items), i, i+1)
		s.mergeOlderTurnItems(threadID, rows)
		done(true)
	})
}

// A refresh can send a summary again after the reader opened it. Keep
// what was loaded if it still accounts for the whole interval and statuses.
func keepLoadedItems(page, current []protocol.TurnItem) []protocol.TurnItem {
	items := make([]protocol.TurnItem, 0, len(page))
	expanded := false
	for _, it := range page {
		if gap := it.Earlier; gap != nil {
			first := slices.IndexFunc(current, func(row protocol.TurnItem) bool { return row.ID == gap.FirstID })
			if first >= 0 {
				start := len(items)
				var known protocol.EarlierItems
				for _, row := range current[first:] {
					if row.RunID != it.RunID || row.MessageID != it.MessageID {
						continue
					}
					items = append(items, row)
					known.Add(row)
					if known.Rows >= gap.Rows {
						break
					}
				}
				if known == *gap {
					expanded = true
					continue
				}
				items = items[:start]
			}
		}
		items = append(items, it)
	}
	if expanded {
		slices.SortFunc(items, protocol.CompareTurnItems)
	}
	return items
}
