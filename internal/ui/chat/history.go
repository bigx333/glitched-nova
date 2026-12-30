// Package chat is what the chats of the desktop and the phone do alike: it
// loads messages and says why they are missing. It draws nothing.
package chat

import (
	"context"
	"errors"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
)

const (
	latestPage  = 200
	loadTimeout = 20 * time.Second
	// maxFailures is how often a load is tried before only the user, or a new
	// connection, tries again.
	maxFailures = 3
	// storePause is how long the hub may take to store text that it has sent.
	storePause = 200 * time.Millisecond
)

// RetryPause is how long the first wait after a failed load is. It doubles.
var RetryPause = 2 * time.Second

// History loads the latest messages of one thread into the app's state: the
// app's own copy first, then the thread's machine, or the hub's copy while that
// machine sleeps. It loads them again when some may have been missed. Its
// methods are for the UI thread.
type History struct {
	// OnLoaded, if set, runs after messages came from the hub.
	OnLoaded func()

	st       *state.AppState
	threadID string
	after    func(time.Duration, func()) // of the view that shows the chat

	epoch     uint64 // the hub's
	seen      missed // what the load took into account
	connected bool
	due       bool // a load follows after storePause

	ownCopy   bool // the app's own copy was read
	hubCopy   bool // the hub's copy was read
	loads     uint64
	copying   uint64 // the load of the hub's copy that is under way, or 0
	loading   uint64 // the load under way, or 0
	loaded    bool
	failures  int
	retryAt   time.Time
	failed    string // why the last load failed
	hubAway   bool   // that was because the app has no hub
	copyShown bool   // the last load gave a copy, as the machine can't be reached
}

// missed changes when messages that were loaded before may be missing some.
type missed struct{ stream, gaps uint64 }

// NewHistory returns the history of a thread. It loads nothing yet.
func NewHistory(st *state.AppState, threadID string) *History {
	return &History{st: st, threadID: threadID, epoch: st.HubEpoch(), seen: missedOf(st, threadID)}
}

func missedOf(st *state.AppState, threadID string) missed {
	return missed{st.ThreadStreamSeq(threadID), st.TextGaps(threadID)}
}

// Watch loads the messages now and whenever that is due, as long as the view
// being built is there.
func (h *History) Watch() {
	c := ui.Current()
	h.after = func(d time.Duration, fn func()) { c.After(d, fn) }
	c.Post(h.Ensure)
	ui.Watch(func() uint64 {
		return h.st.Track(state.DomainData, state.DomainNav, state.DomainThreads, state.DomainConnection)
	}, func(_, _ uint64) { h.Ensure() })
	ui.Watch(func() uint64 {
		h.st.TrackThreadMessages(h.threadID)
		return h.st.TextGaps(h.threadID)
	}, func(_, _ uint64) { h.Ensure() })
}

// Close drops what is still to come.
func (h *History) Close() { h.loading, h.copying, h.after = 0, 0, nil }

// Reload loads the messages again, in place of a load under way.
func (h *History) Reload() {
	h.stale()
	h.Ensure()
}

// TryAgain is Reload for the user, who may tap while messages load: another
// load would discard what that one brings.
func (h *History) TryAgain() {
	if h.loading == 0 {
		h.Reload()
		h.touch()
	}
}

func (h *History) stale() {
	h.loaded, h.loading, h.failures, h.retryAt = false, 0, 0, time.Time{}
}

func (h *History) touch() {
	h.st.TouchThreadMessages(h.threadID)
	h.st.Touch(state.DomainMessages, state.DomainData)
}

// Ensure loads the messages if they aren't here, or may be missing some.
func (h *History) Ensure() {
	st := h.st
	if st.Backend == nil || h.threadID == "" || state.IsPendingLaunchID(h.threadID) {
		return
	}
	if epoch := st.HubEpoch(); epoch != h.epoch {
		*h = History{OnLoaded: h.OnLoaded, st: st, threadID: h.threadID, after: h.after, epoch: epoch, seen: missedOf(st, h.threadID), due: h.due, loads: h.loads}
	}
	connected := st.Connection == state.ConnConnected
	if connected && !h.connected {
		h.hubCopy = false
		h.stale()
	}
	h.connected = connected
	if now := missedOf(st, h.threadID); now != h.seen {
		h.seen = now
		h.hubCopy = false
		if h.after == nil {
			h.stale()
		} else if !h.due {
			h.due = true
			h.after(storePause, func() { h.due = false; h.Reload() })
		}
	}

	cache, hasCache := st.Backend.(state.LocalHistoryCache)
	var since int64
	if hasCache && !h.loaded && !h.ownCopy && len(st.ActiveMessages[h.threadID]) == 0 {
		h.ownCopy = true
		if res, ok := cache.LoadCachedMessages(protocol.MessageListParams{ThreadID: h.threadID, Limit: latestPage}); ok {
			since = res.HighSeq
			h.apply(res)
		}
	}
	if !connected {
		return
	}
	if st.ThreadBoatStatus(h.threadID).DeferReads {
		if hasCache && !h.loaded && !h.hubCopy && h.copying == 0 {
			h.loadHubCopy(cache, since)
		}
		return
	}
	if !h.loaded && h.loading == 0 && h.failures < maxFailures && !time.Now().Before(h.retryAt) {
		h.load()
	}
}

func (h *History) load() {
	h.loads++
	load := h.loads
	h.loading = load
	backend := h.st.Backend
	var res protocol.MessageListResult
	h.st.RunBackend(loadTimeout, func(ctx context.Context) error {
		var err error
		res, err = backend.ListMessages(ctx, protocol.MessageListParams{ThreadID: h.threadID, Limit: latestPage})
		return err
	}, func(err error) {
		if h.loading != load || h.st.HubEpoch() != h.epoch {
			return // a newer load has newer messages, or this is from another hub
		}
		h.loading = 0
		if err != nil {
			h.fail(err)
			return
		}
		h.loaded, h.failures, h.failed, h.copyShown = true, 0, "", res.Cached
		h.apply(res)
		if h.OnLoaded != nil {
			h.OnLoaded()
		}
		h.touch()
	})
}

func (h *History) fail(err error) {
	h.failed = errorText(err)
	h.failures++
	h.hubAway = errors.Is(err, state.ErrBackendUnavailable)
	if h.hubAway {
		h.failures = maxFailures // it loads again once the hub is back
	}
	if h.failures < maxFailures {
		pause := min(RetryPause<<(h.failures-1), 30*time.Second)
		h.retryAt = time.Now().Add(pause)
		if h.after != nil {
			h.after(pause, h.Ensure)
		}
	}
	h.touch()
}

func (h *History) loadHubCopy(cache state.LocalHistoryCache, since int64) {
	h.loads++
	load := h.loads
	h.copying = load
	var res protocol.MessageListResult
	h.st.RunBackend(loadTimeout, func(ctx context.Context) error {
		var err error
		res, err = cache.FetchHubCachedMessages(ctx, protocol.MessageListParams{
			ThreadID: h.threadID, Limit: latestPage, CacheOnly: true, SinceSeq: since,
		})
		return err
	}, func(err error) {
		if h.copying != load || h.st.HubEpoch() != h.epoch {
			return
		}
		h.copying, h.hubCopy = 0, true
		if err == nil && !h.loaded {
			h.apply(res)
		}
		h.touch()
	})
}

// apply takes a latest page. A copy without anything in it says nothing about
// the chat.
func (h *History) apply(res protocol.MessageListResult) {
	st, id := h.st, h.threadID
	switch {
	case st.UpToDate(id, res):
		if res.HasMore && len(st.ActiveMessages[id]) <= latestPage {
			st.NoteEarlierMessages(id) // else older pages are here, and know better
		}
	case !res.Cached || len(res.Messages) > 0 || len(res.TurnItems) > 0 || len(res.Requests) > 0 || len(res.Queue) > 0 || len(res.ReplyActions) > 0:
		st.ApplyMessageList(id, res)
	}
}

// Loaded reports whether the messages here are what the hub has.
func (h *History) Loaded() bool { return h.loaded }

// Loading reports whether messages of a chat that shows none are still to
// come. It is false once loading them has failed.
func (h *History) Loading() bool {
	if h.threadID == "" || state.IsPendingLaunchID(h.threadID) {
		return false
	}
	if h.st.ThreadBoatStatus(h.threadID).DeferReads {
		return h.copying != 0
	}
	return h.loading != 0 || !h.loaded && h.failures == 0 && h.st.Connection != state.ConnDisconnected
}

// Notice says why a chat lacks messages, or only has saved ones.
type Notice struct {
	Icon, Title, Detail string
	Tone                theme.Tone
	Action              string // the button's label, or "" for none
	Busy                bool   // the button's work is under way
	HostID              string // the machine that the button wakes; without one it is for TryAgain
}

// Notice returns why messages may be missing. Its zero value means that none
// are. It goes with DomainThreads, DomainData, DomainMessages and
// DomainConnection.
func (h *History) Notice() Notice {
	st, id := h.st, h.threadID
	if id == "" || state.IsPendingLaunchID(id) {
		return Notice{}
	}
	hostID, host := st.ThreadHost(id)
	saved := len(st.ActiveMessages[id]) > 0 || len(st.ActiveTurnItems[id]) > 0
	if boat := st.ThreadBoatStatus(id); boat.DeferReads {
		n := Notice{Icon: boat.Icon(), Title: boat.Label, Detail: boat.Detail, Tone: boat.Tone, HostID: hostID}
		switch {
		case boat.CanConnect:
			n.Action = "Reconnect"
		case boat.CanWake:
			n.Action = "Wake machine"
		}
		if saved && boat.IsSleeping() && boat.CanWake {
			n.Title, n.Detail, n.Tone = "Asleep, showing saved messages", "", theme.ToneNeutral
		}
		return n
	}
	n := Notice{Icon: "exclamationmark.triangle", Title: "The messages couldn't be loaded", Detail: h.failed, Tone: theme.ToneWarning, Action: "Try again", Busy: h.loading != 0}
	if saved {
		n.Title = "Newer messages couldn't be loaded"
	}
	switch {
	case st.Connection != state.ConnConnected || h.failed != "" && h.hubAway:
		// The connection comes back by itself, and the chat then loads.
		if saved || st.Connection == state.ConnReconnecting {
			return Notice{}
		}
		n.Detail, n.Action = errorText(state.ErrBackendUnavailable), ""
	case h.failed != "":
	case h.copyShown:
		n.Detail = host + " can't be reached right now."
		if saved {
			n.Icon, n.Title, n.Tone = "cloud", "Showing saved messages", theme.ToneNeutral
		}
	default:
		return Notice{}
	}
	return n
}

// errorText says why a load failed, without the network's details.
func errorText(err error) string {
	switch {
	case errors.Is(err, state.ErrBackendUnavailable):
		return "The app isn't connected to the hub."
	case errors.Is(err, client.ErrConnectionLost):
		return "The app lost its connection to the hub."
	case errors.Is(err, context.DeadlineExceeded):
		return "The hub didn't answer in time."
	}
	if rpc := (*protocol.RPCError)(nil); errors.As(err, &rpc) && rpc.Message != "" {
		return rpc.Message
	}
	return err.Error()
}
