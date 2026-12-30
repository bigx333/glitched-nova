package main

import (
	"log"
	"net/url"
	"slices"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/state"
)

const (
	phoneNotifyPrefKey = "phone.notifications"
	phoneNotifyRefused = "Allow them for Glitched Nova in the phone's settings, then turn the switch on again."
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
	save        func(on bool)
	keepRunning func(reason string) (release func())
	dispatch    func(func()) // Onto the UI thread.

	want    bool // What the user chose.
	asking  bool
	hidden  bool // The app is in the background.
	release func()
}

// start connects the shell's switch, with what the user chose before.
func (n *phoneNotifier) start(want bool) {
	n.want = want
	n.sh.OnNotifications = n.set
	n.check(false)
}

func (n *phoneNotifier) set(on bool) {
	n.want = on
	n.save(on)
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
			} else if n.asking {
				return // The answer to that counts.
			}
			if !n.want {
				return
			}
			if ask && !ok {
				n.want = false
				n.save(false)
				n.st.PushToast(state.ToastWarning, "Notifications are not allowed", phoneNotifyRefused)
			}
			n.sh.NotificationsOn = ok
			n.sh.Sync()
		})
	}()
}

// suspend is called as the app goes to the background. The system soon stops
// it there, so while an agent works it asks for the time that it can get.
func (n *phoneNotifier) suspend() {
	n.hidden = true
	if n.release == nil && n.sh.NotificationsOn &&
		slices.ContainsFunc(slices.Concat(n.st.Threads, n.st.Captains), func(th protocol.Thread) bool { return !th.Archived && th.AtWork() }) {
		n.release = n.keepRunning("Waiting for your agents")
	}
}

// resume is called as the app is back. The user may have been in the settings.
func (n *phoneNotifier) resume() {
	n.hidden = false
	if n.release != nil {
		n.release()
		n.release = nil
	}
	n.check(false)
}

// tell shows a notification about a thread, unless the user looks at it. Its
// ID is the link that a tap opens, so a thread has one notification at most.
func (n *phoneNotifier) tell(threadID, title, subtitle, body string) {
	if !n.hidden && n.sh.OnScreenThreadID(n.st) == threadID {
		return
	}
	link := url.URL{Scheme: "nova", Host: "thread", Path: "/" + threadID}
	if hub := n.st.ActiveHub.ID; hub != "" {
		link.RawQuery = url.Values{"hub": {hub}}.Encode()
	}
	go func() {
		if err := n.show(link.String(), title, subtitle, body); err != nil {
			log.Printf("nova mobile: notification: %v", err)
		}
	}()
}
