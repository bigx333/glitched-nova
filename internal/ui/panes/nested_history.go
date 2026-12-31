package panes

import (
	"context"
	"errors"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

// nestedHistory is the state of reading a nested thread's saved messages.
type nestedHistory struct {
	loading *ui.Signal[bool]
	failed  *ui.Signal[string]
	hasMore *ui.Signal[bool]
	reload  func()
}

// loadNestedHistory reads the messages of the pane's thread when the pane
// opens, when its thread changes, and when the hub or the thread's machine
// comes back. An archived thread sends no events, so nothing else would.
func (m *Manager) loadNestedHistory(st *state.AppState, target func() string) *nestedHistory {
	c := ui.Current()
	h := &nestedHistory{loading: ui.NewSignal(true), failed: ui.NewSignal(""), hasMore: ui.NewSignal(false)}

	type source struct {
		threadID  string
		connected bool
		online    bool // the thread's machine, when known
		asleep    bool // only the hub's copy can be read, which doesn't wake the machine
		stream    uint64
	}
	var gen int
	ui.OnCleanup(func() { gen++ }) // a late reply must not replace newer messages
	load := func(src source) {
		gen++
		mine := gen
		h.failed.Set("")
		h.loading.Set(true)
		if src.threadID == "" || st.Backend == nil || state.IsPendingLaunchID(src.threadID) {
			h.loading.Set(false)
			return
		}
		params := protocol.MessageListParams{ThreadID: src.threadID, Limit: 200, PageTurnItems: true}
		cache, hasCache := st.Backend.(state.LocalHistoryCache)
		if hasCache && len(st.MessagesFor(src.threadID)) == 0 {
			if cached, ok := cache.LoadCachedMessages(params); ok && hasHistory(cached) {
				h.hasMore.Set(cached.HasMore)
				st.ApplyMessageList(src.threadID, cached)
			}
		}
		if !src.connected {
			return
		}
		read := st.Backend.ListMessages
		if src.asleep {
			if !hasCache {
				h.loading.Set(false)
				return
			}
			params.CacheOnly = true
			read = cache.FetchHubCachedMessages
		}
		hub, reading := st.HubEpoch(), st.StartMessageRead(src.threadID)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			res, err := read(ctx, params)
			m.postUICtx(c, st, func() {
				if mine != gen || hub != st.HubEpoch() {
					return
				}
				h.loading.Set(false)
				if err != nil {
					if !errors.Is(err, state.ErrBackendUnavailable) {
						h.failed.Set(err.Error())
					}
					return
				}
				switch reading.Age(res) {
				case state.PageObsolete:
					h.reload()
					return
				case state.PageOld, state.PageRemoved:
					return
				}
				have := len(st.MessagesFor(src.threadID))
				if st.UpToDate(src.threadID, res) || have > 0 && src.asleep && !hasHistory(res) {
					if res.HasMore && have <= params.Limit {
						h.hasMore.Set(true)
					}
					return
				}
				h.hasMore.Set(res.HasMore)
				reading.Apply(res)
			})
		}()
	}

	current := func() source {
		st.Track(state.DomainThreads, state.DomainConnection, state.DomainData)
		id := target()
		return source{
			threadID:  id,
			connected: st.Connection == state.ConnConnected,
			online:    st.ThreadHostOnline(id),
			asleep:    st.ThreadSandboxStatus(id).DeferReads,
			stream:    st.ThreadStreamSeq(id),
		}
	}
	h.reload = func() { load(ui.Untrack(current)) }
	ui.Watch(current, func(now, before source) {
		if now.threadID != before.threadID {
			h.hasMore.Set(false)
		}
		load(now)
	})
	return h
}

func hasHistory(r protocol.MessageListResult) bool {
	return len(r.Messages) > 0 || len(r.TurnItems) > 0 || len(r.Requests) > 0 || len(r.Queue) > 0 || len(r.ReplyActions) > 0
}

// empty says why the pane has no messages to show.
func (h *nestedHistory) empty(st *state.AppState, threadID, key, iconName, title string) {
	st.Track(state.DomainConnection, state.DomainData)
	machine := st.ThreadSandboxStatus(threadID)
	switch why := h.failed.Get(); {
	case why != "":
		theme.EmptyState("exclamationmark.triangle", "The messages couldn't be loaded", why, func() {
			theme.Button("nested-history-retry-"+key, theme.ButtonSpec{Variant: theme.ButtonSecondary, Label: "Try Again"}).OnClick(h.reload)
		})
	case st.Connection != state.ConnConnected:
		theme.EmptyState(iconName, title, "The messages load once Nova is connected.", nil)
	case h.loading.Get():
		theme.EmptyState(iconName, title, "Loading messages…", nil)
	case machine.DeferReads:
		theme.EmptyState(machine.Icon(), machine.Label, machine.Detail, paneWakeAction(st, resolveThreadHostID(st, threadID), key, machine))
	default:
		theme.EmptyState(iconName, title, "No messages in this nested conversation yet.", nil)
	}
}
