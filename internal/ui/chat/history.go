// Package chat is what the chats of the desktop and the phone do alike: it
// loads messages, says why they are missing, and does what a message offers. It
// draws nothing.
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
	run      state.RunCall
	threadID string
	view     *view // that shows the chat, or nil

	epoch     uint64 // the hub's
	seen      missed // what the load took into account
	connected bool
	due       bool // a load follows after storePause

	ownCopy  bool  // the app's own copy was read
	hubCopy  bool  // the hub's copy was read
	copyErr  error // or why it couldn't be
	current  *load // the one under way, or nil
	loaded   bool
	failures int
	retryAt  time.Time
	failed   string // why the last load failed
	hubAway  bool   // that was because the app has no hub
	copied   copied // what the last load gave
}

// view is a chat on screen. What it waits for ends with it.
type view struct {
	after func(time.Duration, func()) (cancel func())
	waits map[*byte]func() // cancel them
}

func newView(after func(time.Duration, func()) func()) *view {
	return &view{after: after, waits: map[*byte]func(){}}
}

// load is one read of a chat. It has all that it needs, as the History may
// change meanwhile. Only the result of the current one counts.
type load struct {
	hub    state.Backend // the one on screen when it began
	params protocol.MessageListParams
	copy   bool // it reads the hub's copy, as the machine sleeps
}

// copied says whose copy of the chat an answer is.
type copied int

const (
	notCopied copied = iota
	byHub            // the hub can't reach the machine
	byApp            // the hub didn't answer
)

// missed changes when messages that were loaded before may be missing some.
type missed struct {
	host         string
	stream, gaps uint64
}

// NewHistory returns the history of a thread. It loads nothing yet.
func NewHistory(st *state.AppState, threadID string) *History {
	return &History{st: st, run: st.RunBackend, threadID: threadID, epoch: st.HubEpoch(), seen: missedOf(st, threadID)}
}

func missedOf(st *state.AppState, threadID string) missed {
	host, _ := st.ThreadHost(threadID)
	return missed{host, st.ThreadStreamSeq(threadID), st.TextGaps(threadID)}
}

// Watch loads the messages now and whenever that is due, as long as the view
// being built is there.
func (h *History) Watch() {
	c := ui.Current()
	v := newView(c.After)
	if h.view != nil {
		h.leave()
	}
	h.view = v
	ui.OnCleanup(func() {
		if h.view == v {
			h.leave()
		}
	})
	c.Post(func() { h.open(v) })
	ui.Watch(func() uint64 {
		return h.st.Track(state.DomainData, state.DomainNav, state.DomainThreads, state.DomainConnection)
	}, func(_, _ uint64) { h.Ensure() })
	ui.Watch(func() uint64 {
		h.st.TrackThreadMessages(h.threadID)
		return h.st.TextGaps(h.threadID)
	}, func(_, _ uint64) { h.Ensure() })
}

// leave ends the view: what it waits for won't come, and a load under way is
// dropped. The next view loads what is missing.
func (h *History) leave() {
	if h.view != nil {
		for _, cancel := range h.view.waits {
			cancel()
		}
		h.view = nil
	}
	if h.due || !h.loaded {
		h.due = false
		h.stale()
	}
}

// later runs fn after d, for as long as the view is there and the app stays on
// the hub.
func (h *History) later(d time.Duration, fn func()) {
	v, epoch := h.view, h.epoch
	key := new(byte)
	v.waits[key] = v.after(d, func() {
		delete(v.waits, key)
		if h.view == v && h.st.HubEpoch() == epoch {
			fn()
		}
	})
}

// open loads the messages for v, unless it has gone already.
func (h *History) open(v *view) {
	if h.view == v {
		h.Ensure()
	}
}

// Close ends the history for good: without a thread it loads nothing, and drops
// what is still to come.
func (h *History) Close() {
	h.leave()
	h.threadID, h.current = "", nil
}

// Reload loads the messages again, in place of a load under way.
func (h *History) Reload() {
	h.stale()
	h.Ensure()
}

// TryAgain is Reload for the user, who may tap while messages load: another
// load would discard what that one brings.
func (h *History) TryAgain() {
	if !h.reading() {
		h.Reload()
	}
}

// reading reports whether more than a copy is being read.
func (h *History) reading() bool { return h.current != nil && !h.current.copy }

func (h *History) stale() {
	h.loaded, h.current, h.failures, h.retryAt = false, nil, 0, time.Time{}
}

// end is for a removed thread: nothing is to come. Once the thread is back, it
// loads as after a lost connection.
func (h *History) end() {
	h.stale()
	h.loaded, h.failed, h.copied, h.connected = true, "", notCopied, false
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
		if !st.KnowsThread(h.threadID) {
			h.current = nil
			return // the chat of the hub before, still on screen
		}
		*h = History{OnLoaded: h.OnLoaded, st: st, run: h.run, threadID: h.threadID, view: h.view, epoch: epoch, seen: missedOf(st, h.threadID)}
	}
	if st.ThreadRemoved(h.threadID) {
		h.end()
		return
	}
	connected := st.Connection == state.ConnConnected
	if connected && !h.connected {
		h.hubCopy = false
		h.stale()
		if h.hubAway {
			h.failed = ""
		}
	}
	h.connected = connected
	if now := missedOf(st, h.threadID); now != h.seen {
		h.seen = now
		h.hubCopy = false
		if h.view == nil {
			h.stale()
		} else if !h.due {
			h.due = true
			h.later(storePause, func() { h.due = false; h.Reload() })
		}
	}

	hub := st.PinHub()
	cache, hasCache := hub.(state.LocalHistoryCache)
	latest := protocol.MessageListParams{ThreadID: h.threadID, Limit: latestPage, PageTurnItems: true}
	var since int64
	if hasCache && !h.loaded && !h.ownCopy && len(st.ActiveMessages[h.threadID]) == 0 {
		h.ownCopy = true
		read := st.StartMessageRead(h.threadID)
		if res, ok := cache.LoadCachedMessages(latest); ok {
			since = res.HighSeq
			h.apply(read, res)
		}
	}
	if !connected || h.loaded {
		return
	}
	if st.ThreadSandboxStatus(h.threadID).DeferReads {
		if hasCache && !h.hubCopy && (h.current == nil || !h.current.copy) {
			latest.CacheOnly, latest.SinceSeq = true, since
			h.start(&load{hub: hub, params: latest, copy: true})
		}
		return
	}
	if !h.reading() && h.failures < maxFailures && !time.Now().Before(h.retryAt) {
		h.start(&load{hub: hub, params: latest})
	}
}

// start runs l in place of a load under way.
func (h *History) start(l *load) {
	h.current = l
	if h.failed != "" || h.copied != notCopied {
		h.touch() // the notice's button is busy now
	}
	epoch, read := h.epoch, h.st.StartMessageRead(h.threadID)
	var res protocol.MessageListResult
	h.run(loadTimeout, func(ctx context.Context) (err error) {
		if l.copy {
			res, err = l.hub.(state.LocalHistoryCache).FetchHubCachedMessages(ctx, l.params)
		} else {
			res, err = l.hub.ListMessages(ctx, l.params)
		}
		return err
	}, func(err error) {
		if h.current != l || h.st.HubEpoch() != epoch {
			return // a newer load has newer messages, or this is from another hub
		}
		h.current = nil
		age := read.Age(res)
		switch {
		case age == state.PageRemoved:
			h.end()
		case age == state.PageObsolete: // An error, too, says nothing about what is here now.
			h.stale() // what is here now needs a load of its own
		case l.copy:
			h.hubCopy, h.copyErr = true, err
			if err == nil {
				h.apply(read, res)
			}
		case err != nil:
			h.fail(err)
			return
		default:
			h.loaded, h.failures, h.failed, h.copied = true, 0, "", copyOf(res)
			h.apply(read, res)
			if h.OnLoaded != nil {
				h.OnLoaded()
			}
		}
		h.touch()
	})
}

func copyOf(res protocol.MessageListResult) copied {
	switch {
	case res.OwnCopy:
		return byApp
	case res.Cached:
		return byHub
	}
	return notCopied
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
		if h.view != nil {
			h.later(pause, h.Ensure)
		}
	}
	h.touch()
}

// apply takes a latest page. A copy without anything in it says nothing about
// the chat.
func (h *History) apply(read state.MessageRead, res protocol.MessageListResult) {
	st, id := h.st, h.threadID
	switch {
	case read.Age(res) != state.PageCurrent:
	case st.UpToDate(id, res):
		switch {
		case !res.HasMore && !res.Cached:
			st.NoEarlierMessages(id)
		case res.HasMore && len(st.ActiveMessages[id]) <= latestPage:
			st.NoteEarlierMessages(id) // else older pages are here, and know better
		}
	case !res.Cached || len(res.Messages) > 0 || len(res.TurnItems) > 0 || len(res.Requests) > 0 || len(res.Queue) > 0 || len(res.ReplyActions) > 0:
		read.Apply(res)
	}
}

// Loaded reports whether the messages here are what the hub has.
func (h *History) Loaded() bool { return h.loaded }

// Settled reports whether the messages here are all that is to come for now:
// what the hub has, or a copy while the hub or the thread's machine is away.
func (h *History) Settled() bool {
	switch {
	case h.loaded:
		return true
	case h.current != nil:
		return false
	case h.st.Connection != state.ConnConnected:
		return h.ownCopy || len(h.st.ActiveMessages[h.threadID]) > 0
	}
	return h.hubCopy && h.st.ThreadSandboxStatus(h.threadID).DeferReads
}

// Loading reports whether messages of a chat that shows none are still to
// come. It is false once loading them has failed.
func (h *History) Loading() bool {
	if h.threadID == "" || state.IsPendingLaunchID(h.threadID) {
		return false
	}
	if h.st.ThreadSandboxStatus(h.threadID).DeferReads {
		return h.current != nil && h.current.copy
	}
	return h.current != nil || !h.loaded && h.failures == 0 && h.st.Connection != state.ConnDisconnected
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
// are. It goes with DomainThreads, DomainData, DomainMessages,
// DomainConnection and the thread's messages.
func (h *History) Notice() Notice {
	st, id := h.st, h.threadID
	if id == "" || state.IsPendingLaunchID(id) {
		return Notice{}
	}
	hostID, host := st.ThreadHost(id)
	saved := len(st.ActiveMessages[id]) > 0 || len(st.ActiveTurnItems[id]) > 0
	if machine := st.ThreadSandboxStatus(id); machine.DeferReads {
		n := Notice{Icon: machine.Icon(), Title: machine.Label, Detail: machine.Detail, Tone: machine.Tone, HostID: hostID}
		switch {
		case machine.CanConnect:
			n.Action = "Reconnect"
		case machine.CanWake:
			n.Action = "Wake machine"
		}
		if saved && machine.IsSleeping() && machine.CanWake {
			n.Title, n.Detail, n.Tone = "Asleep, showing saved messages", "", theme.ToneNeutral
		}
		return n
	}
	n := Notice{Icon: "exclamationmark.triangle", Title: "The messages couldn't be loaded", Detail: h.failed, Tone: theme.ToneWarning, Action: "Try again", Busy: h.reading()}
	if saved {
		n.Title = "Newer messages couldn't be loaded"
	}
	switch {
	case st.Connection != state.ConnConnected:
		// The connection comes back by itself, and the chat then loads.
		if saved || st.Connection == state.ConnReconnecting {
			return Notice{}
		}
		n.Detail, n.Action = errorText(state.ErrBackendUnavailable), ""
	case h.failed != "":
	case h.copied != notCopied:
		n.Detail = host + " can't be reached right now."
		if h.copied == byApp {
			n.Detail = "The hub didn't answer."
		}
		if saved {
			n.Icon, n.Title, n.Tone = "cloud", "Showing saved messages", theme.ToneNeutral
			if h.copied == byApp {
				n.Detail = ""
			}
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
