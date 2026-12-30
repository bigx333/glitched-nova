//go:build android

package main

import (
	"cmp"
	"context"
	"os/exec"
	"strings"

	"github.com/egoist/mygo/plugins/push"

	"glitched-nova/internal/protocol"
)

// The plugin is for Android only so far: with it, an iPhone build needs a
// profile for push notifications.

func connectPhonePush(p *phonePush) bool {
	if model, err := exec.Command("getprop", "ro.product.model").Output(); err == nil {
		p.name = cmp.Or(strings.TrimSpace(string(model)), p.name)
	}
	p.configure = func(ctx context.Context, f protocol.PushFirebase) error {
		return push.Configure(ctx, push.Firebase{ProjectID: f.ProjectID, AppID: f.AppID, APIKey: f.APIKey, SenderID: f.SenderID})
	}
	p.register = push.Register
	push.OnToken(func(string) { p.change(func(w *pushWant) { w.token++ }) })
	return true
}

func onPushArrived(fn func(pushedMessage)) {
	push.OnMessage(func(data []byte) { fn(readPushed(data)) })
}

// onPushOpened is called before the app runs, for the tap that starts it.
func onPushOpened(open func(link string)) {
	push.OnOpened(func(data []byte) { open(cmp.Or(readPushed(data).Link, phonePushTestLink)) })
}
