package main

import (
	"log"
	"maps"
	"slices"
	"strings"
	"time"

	"glitched-nova/internal/notice"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/state"
)

const (
	phoneNotifyPrefKey = "phone.notifications"
	phoneOpenPrefKey   = "phone.notifications.open"
	phoneNotifyRefused = "Allow them for Glitched Nova in the phone's settings, then turn the switch on again."
)

const (
	// phoneHoldMax is what Android gives a short foreground service. Before
	// Android 14 nothing else ends it.
	phoneHoldMax = 3 * time.Minute
	// phoneHoldIdle is how long the app stays once no agent works: a missed
	// end of a run is told of by then, or the next run has started.
	phoneHoldIdle = defaultRunEndGrace + 5*time.Second
)

// phoneNotifier shows the phone's own notifications, for the events that the
// desktop has them for. Its switch belongs to this phone, unlike the hub's
// SystemNotifications, which the desktop apps share, and is on only while the
// system allows notifications. All but the functions it holds is used on the
// UI thread.
type phoneNotifier struct {
	st *state.AppState
	sh *mobile.Shell

	allowed     func() bool // Not on the UI thread, as ask and show.
	ask         func() bool
	show        func(id, title, subtitle, body string) error
	remove      func(id string)
	save        func(on bool)
	keepRunning func(reason string) (release func())
	push        *phonePush   // nil if hubs can't send to this phone
	dispatch    func(func()) // Onto the UI thread.

	// open has the notifications that ask for an answer, with the keys of
	// their requests. It is saved, as they stay when the system ends the app.
	open     map[string]string
	saveOpen func(map[string]string)
	fresh    map[string]bool // Those that the app showed itself since it is back.
	posted   chan struct{}   // Closed once the last one is shown or removed.

	want     bool // What the user chose.
	chosen   bool // The user used the switch, or was asked.
	asking   bool
	byItself bool // The app asks, not the user's tap on the switch.
	hidden   bool // The app is in the background.
	allows   bool // The system does, as it last said.

	// While the app is held in the background.
	release   func()
	max, idle *time.Timer
}

// active reports whether notifications come: the user wants them, and the
// system is known to allow them.
func (n *phoneNotifier) active() bool { return n.want && n.allows }

// tellPush has the hub know what the user wants and sees.
func (n *phoneNotifier) tellPush() {
	on, may, front := n.want, n.active(), !n.hidden
	n.push.change(func(w *pushWant) { w.on, w.may, w.front = on, may, front })
}

// start connects the shell, with what the user chose before, if anything.
func (n *phoneNotifier) start(want, chosen bool) {
	n.want, n.chosen = want, chosen
	n.sh.OnNotifications = n.set
	n.st.OnMessageAccepted = n.offer
	n.tellPush()
	n.check(false)
}

// offer asks once by itself, as the user has sent something to hear back
// from. A refusal needs no word on it, and stays.
func (n *phoneNotifier) offer() {
	if !n.chosen && !n.hidden { // The system can't ask in the background.
		n.byItself = true
		n.set(true)
	}
}

func (n *phoneNotifier) set(on bool) {
	n.want, n.chosen, n.allows = on, true, false
	n.save(on)
	n.tellPush()
	n.check(true)
}

// check has the switch show whether notifications come, and may ask the user
// to allow them.
func (n *phoneNotifier) check(ask bool) {
	if !n.want || n.asking {
		return
	}
	n.asking = ask
	go func() {
		ok := n.allowed() || ask && n.ask()
		n.dispatch(func() {
			if ask {
				n.asking = false
				defer func() { n.byItself = false }()
			} else if n.asking {
				return // The answer to that counts.
			}
			if !n.want {
				return
			}
			if ask && !ok {
				n.want = false
				n.save(false)
				if !n.byItself {
					n.st.PushToast(state.ToastWarning, "Notifications are not allowed", phoneNotifyRefused)
				}
			}
			n.allows, n.sh.NotificationsOn = ok, ok
			n.tellPush()
			n.sh.Sync()
		})
	}()
}

// suspend is called as the app goes to the background. The system soon stops
// it there, so while an agent works it asks for the time that it can get, or until
// the hub sends the notifications.
func (n *phoneNotifier) suspend() {
	n.hidden = true
	n.tellPush()
	n.hold()
}

// hold is called as the app goes to the background, and there as the app may leave
// the notifications to the hub, or no longer.
func (n *phoneNotifier) hold() {
	sends := n.push.sends(n.st.ActiveHub.ID)
	if sends {
		n.letGo()
	}
	if n.hidden && n.release == nil && n.active() && !sends && n.waiting() {
		n.release = n.keepRunning("Waiting for your agents")
		n.after(&n.max, phoneHoldMax, n.letGo)
	}
}

// waiting reports whether a thread may still have something to tell. One that
// waits for the user has told it.
func (n *phoneNotifier) waiting() bool {
	return slices.ContainsFunc(slices.Concat(n.st.Threads, n.st.Captains, n.st.AllCrew()), func(th protocol.Thread) bool {
		return !th.Archived && th.AtWork() && !n.st.NeedsYou(th)
	})
}

// workChanged is called as threads and requests change.
func (n *phoneNotifier) workChanged() {
	switch {
	case n.release == nil:
	case n.waiting():
		stopTimer(&n.idle)
	case n.idle == nil:
		n.after(&n.idle, phoneHoldIdle, func() {
			if !n.waiting() {
				n.letGo()
			}
		})
	}
}

// after sets the timer in slot, which runs fn on the UI thread unless it was
// stopped by then.
func (n *phoneNotifier) after(slot **time.Timer, d time.Duration, fn func()) {
	var t *time.Timer
	t = time.AfterFunc(d, func() {
		n.dispatch(func() {
			if *slot == t {
				*slot = nil
				fn()
			}
		})
	})
	*slot = t
}

func stopTimer(slot **time.Timer) {
	if *slot != nil {
		(*slot).Stop()
		*slot = nil
	}
}

// letGo has the system stop the app in the background as it likes.
func (n *phoneNotifier) letGo() {
	stopTimer(&n.max)
	stopTimer(&n.idle)
	if n.release != nil {
		n.release()
		n.release = nil
	}
}

// resume is called as the app is back. The user may have been in the settings.
func (n *phoneNotifier) resume() {
	n.hidden = false
	clear(n.fresh)
	n.letGo()
	n.tellPush()
	n.check(false)
}

// tell shows a notification about a thread. Its ID is the link that a tap opens,
// so a thread has one notification at most.
// request is the key of the one that it is about, or "".
func (n *phoneNotifier) tell(threadID, request, title, subtitle, body string) {
	if n.hidden && n.push.sends(n.st.ActiveHub.ID) {
		return // The hub says later what got here.
	}
	id := n.link(threadID)
	n.note(id, request)
	if n.fresh == nil {
		n.fresh = make(map[string]bool)
	}
	n.fresh[id] = true
	n.post(func() {
		if err := n.show(id, title, subtitle, body); err != nil {
			log.Printf("nova mobile: notification: %v", err)
		}
	})
}

// note records which request the notification id asks about, or "" for none.
func (n *phoneNotifier) note(id, request string) {
	if n.open[id] == request {
		return
	}
	if n.open == nil {
		n.open = make(map[string]string)
	}
	if n.open[id] = request; request == "" {
		delete(n.open, id)
	}
	n.saveOpen(maps.Clone(n.open))
}

// link is the ID of the notification about a thread of the hub on screen.
func (n *phoneNotifier) link(threadID string) string {
	return notice.ThreadLink(threadID, n.st.ActiveHub.ID)
}

// post runs fn off the UI thread, after those before it.
func (n *phoneNotifier) post(fn func()) {
	before, done := n.posted, make(chan struct{})
	n.posted = done
	go func() {
		defer close(done)
		if before != nil {
			<-before
		}
		fn()
	}()
}

// forgetAnswered removes the notifications of requests that no longer wait for
// the user. One that the app doesn't know of goes only if the hub has just
// listed all of its thread's, which listed tells. None goes while the hub may
// have put another in its place, or while the thread asks something else, whose
// notification that may be by now.
func (n *phoneNotifier) forgetAnswered(listed func(threadID string) bool) {
	hub := n.st.ActiveHub.ID
	if n.active() && !n.push.knows(hub) {
		return
	}
	for id, request := range n.open {
		threadID, _, _ := strings.Cut(request, "/")
		if id != n.link(threadID) {
			continue // Of another hub.
		}
		all := n.st.ActiveRequests[threadID]
		known := slices.ContainsFunc(all, func(req protocol.RuntimeRequest) bool { return req.Key() == request })
		asks := slices.ContainsFunc(all, func(req protocol.RuntimeRequest) bool {
			return req.Status == protocol.RequestStatusPending && (req.Key() == request || n.push.sender(hub))
		})
		if asks || !known && !listed(threadID) {
			continue
		}
		n.post(func() {
			n.remove(id)
			// Forgotten only now: the system may end the app before it is gone.
			n.dispatch(func() {
				if n.open[id] == request { // No other took its place.
					delete(n.open, id)
					n.saveOpen(maps.Clone(n.open))
				}
			})
		})
	}
}
