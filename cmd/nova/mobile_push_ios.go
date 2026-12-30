//go:build ios

package main

import (
	"cmp"
	"context"

	"github.com/egoist/mygo/plugins/push"

	"glitched-nova/internal/protocol"
)

// With the plugin, a build for iPhones needs a profile with the capability Push
// Notifications. The profile also says which of Apple's two servers the app
// belongs to. The hub finds that out by itself.

func connectPhonePush(p *phonePush) bool {
	p.name, p.system = "iPhone", protocol.PushSystemIOS
	p.configure = func(context.Context, protocol.PushFirebase) error { return nil }
	p.register = push.Register
	push.OnToken(func(string) { p.change(func(w *pushWant) { w.token++ }) })
	return true
}

// onPushArrived has the system ask whether to show one while the app is in front.
func onPushArrived(n *phoneNotifier) {
	push.SetPresentation(func(data []byte) bool { return n.present(readPushed(data), phonePresentTime) })
}

// onPushOpened is called before the app runs, for the tap that starts it.
func onPushOpened(open func(link string)) {
	push.OnOpened(func(data []byte) { open(cmp.Or(readPushed(data).Link, phonePushTestLink)) })
}
