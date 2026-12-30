package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"net/url"
	"slices"
	"sync"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

const (
	phonePushIDKey   = "phone.push.id"
	phonePushHubsKey = "phone.push.hubs"

	phonePushTestLink = "nova://settings/notifications" // what a tap on the hub's test opens
)

// pushCall calls a hub.
type pushCall func(ctx context.Context, method string, params, result any) error

// pushLink is one connection to the hub in use. The hub forgets with each what
// the phone said of itself.
type pushLink struct {
	hub  string
	call pushCall
}

// phonePush has the hubs send this phone's notifications, so that they come
// also while the app is closed. A hub without a key for that, or a phone without
// Google's services, leaves all to the phoneNotifier, as before.
//
// Changes only say what is wanted now. run alone calls the hub, one call after
// the other, until the hub knows it.
type phonePush struct {
	id, name string
	// The system's part. Neither runs on the UI thread. register is called only
	// while notifications are allowed, as it would ask for that.
	configure func(ctx context.Context, f protocol.PushFirebase) error
	register  func(ctx context.Context) (token string, err error)
	allowed   func() bool
	// dial calls a saved hub that may not be the one in use.
	dial func(hub string) (call pushCall, done func(), err error)
	// asked hears of the requests that the hub told of while the user was away.
	asked    func(hub string, told []protocol.PushTold)
	saveHubs func([]string)
	// problem hears why this phone can't take part, or "".
	problem func(string)

	wake chan struct{}

	mu      sync.Mutex
	want    pushWant
	forgets []forgottenHub
	hubs    map[string]bool // those that may send to this phone
	covered string          // the hub in use, if it does
	settled pushWant        // the last that run is through with, however it went

	// Only run uses these.
	firebase *protocol.PushFirebase // the app can have only one until it ends
	done     pushWant               // what the hub knows
}

// phoneError is a reason that lies with this phone, not with the hub.
type phoneError struct{ error }

// pushWant is what the hub in use should know.
type pushWant struct {
	link  *pushLink
	on    bool // what the user chose
	may   bool // and the system allows it
	front bool
	token int // counts changes of the address
	look  int // counts when to read the hub's state again
}

// forgottenHub can still be called, although it is no longer saved.
type forgottenHub struct {
	id   string
	call pushCall
	done func()
}

func newPhonePush(id string, hubs []string) *phonePush {
	p := &phonePush{id: id, name: "Phone", hubs: make(map[string]bool), wake: make(chan struct{}, 1)}
	for _, h := range hubs {
		p.hubs[h] = true
	}
	return p
}

// serve joins the app's parts.
func (p *phonePush) serve(n *phoneNotifier, m *MobileHubManager, b *clientBackend) {
	n.push, m.push = p, p
	p.allowed, p.dial = n.allowed, m.dialForPush
	p.problem = func(why string) {
		n.dispatch(func() {
			if n.st.PhonePushProblem != why {
				n.st.PhonePushProblem = why
				n.st.Touch(state.DomainData)
			}
		})
	}
	p.asked = func(hub string, told []protocol.PushTold) {
		n.dispatch(func() {
			n.pushed(hub, told, func() {
				b.askFor(protocol.HintEvent{Table: protocol.TableRuntimeRequests, Op: protocol.HintUpdate})
			})
		})
	}
}

// change notes what is wanted now.
func (p *phonePush) change(fn func(w *pushWant)) {
	if p == nil {
		return
	}
	p.mu.Lock()
	fn(&p.want)
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// covers reports whether a hub sends what happens while the app isn't in front.
func (p *phonePush) covers(hub string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return hub != "" && p.covered == hub
}

// forget has a hub that is no longer saved stop sending.
func (p *phonePush) forget(hub forgottenHub) {
	p.change(func(*pushWant) { p.forgets = append(p.forgets, hub) })
}

// leaveForgotten asks once: nobody can call that hub later.
func (p *phonePush) leaveForgotten(ctx context.Context, hub forgottenHub) {
	defer hub.done()
	p.mu.Lock()
	sends := p.hubs[hub.id]
	p.mu.Unlock()
	if !sends {
		return
	}
	if err := p.within(ctx, func(ctx context.Context) error { return p.leave(ctx, hub.call) }); err != nil {
		log.Printf("nova mobile: a forgotten hub may still send notifications: %v", err)
	}
	p.setHub(hub.id, false)
}

func (p *phonePush) leave(ctx context.Context, call pushCall) error {
	return call(ctx, protocol.MethodPushUnregister, protocol.PushPhoneParams{PhoneID: p.id}, nil)
}

func (p *phonePush) setHub(hub string, sends bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.hubs[hub] == sends {
		return
	}
	if p.hubs[hub] = sends; !sends {
		delete(p.hubs, hub)
	}
	p.saveHubs(slices.Sorted(maps.Keys(p.hubs)))
}

func (p *phonePush) cover(hub string) {
	p.mu.Lock()
	p.covered = hub
	p.mu.Unlock()
}

// run tells the hubs until ctx ends.
func (p *phonePush) run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.wake:
		}
		p.mu.Lock()
		want, forgets := p.want, p.forgets
		p.forgets = nil
		p.mu.Unlock()
		for _, hub := range forgets {
			p.leaveForgotten(ctx, hub)
		}
		p.settle(ctx, want)
		p.mu.Lock()
		p.settled = want
		p.mu.Unlock()
	}
}

func (p *phonePush) settle(ctx context.Context, want pushWant) {
	switch {
	case !want.on:
		p.cover("")
		p.done = pushWant{}
		p.leaveAll(ctx, want.link)
	case want.link == nil || !want.may || want == p.done:
	default:
		err := p.within(ctx, func(ctx context.Context) error { return p.join(ctx, want) })
		if phone, ok := errors.AsType[phoneError](err); ok {
			p.problem(phone.Error())
		} else if err == nil {
			p.problem("")
		}
		if err != nil {
			p.cover("")
			p.done = pushWant{} // The next change tries again.
			log.Printf("nova mobile: the hub's notifications: %v", err)
			return
		}
		p.done = want
	}
}

func (p *phonePush) within(ctx context.Context, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return fn(ctx)
}

// leaveAll has no hub send any more. One that doesn't answer is asked again at the
// next change.
func (p *phonePush) leaveAll(ctx context.Context, link *pushLink) {
	p.mu.Lock()
	hubs := slices.Sorted(maps.Keys(p.hubs))
	p.mu.Unlock()
	for _, hub := range hubs {
		err := p.within(ctx, func(ctx context.Context) error {
			if link != nil && link.hub == hub {
				return p.leave(ctx, link.call)
			}
			call, done, err := p.dial(hub)
			if err != nil {
				return err
			}
			defer done()
			return p.leave(ctx, call)
		})
		if err != nil && !errors.Is(err, client.ErrHubNotFound) {
			log.Printf("nova mobile: a hub still sends notifications: %v", err)
			continue
		}
		p.setHub(hub, false)
	}
}

// join tells the hub in use about this phone. Without an error, covered is
// right.
func (p *phonePush) join(ctx context.Context, want pushWant) error {
	hub, call := want.link.hub, want.link.call
	fresh := want.link != p.done.link || want.token != p.done.token || want.look != p.done.look || !p.done.may
	if !fresh {
		return p.present(ctx, want)
	}
	var status protocol.PushStatus
	if err := call(ctx, protocol.MethodPushStatus, nil, &status); err != nil {
		var refused *protocol.RPCError
		if errors.As(err, &refused) {
			p.cover("") // It is older, or doesn't let this phone.
			return nil
		}
		return err
	}
	if status.Firebase == nil {
		p.cover("")
		return nil
	}
	if p.firebase == nil {
		if err := p.configure(ctx, *status.Firebase); err != nil {
			return phoneError{err}
		}
		p.firebase = status.Firebase
	} else if *p.firebase != *status.Firebase {
		return phoneError{errors.New("another hub's Firebase project is in use until the app is started again")}
	}
	if !p.allowed() {
		return errors.New("the system no longer allows them")
	}
	token, err := p.register(ctx)
	if err != nil {
		return phoneError{err}
	}
	// First, so that the hub sends nothing for what the user sees.
	if err := p.present(ctx, want); err != nil {
		return err
	}
	p.setHub(hub, true) // Also if the answer gets lost.
	if err := call(ctx, protocol.MethodPushRegister, protocol.PushRegisterParams{
		PhoneID: p.id, Name: p.name, System: protocol.PushSystemAndroid, Token: token, HubRef: hub,
	}, &status); err != nil {
		return err
	}
	// While Google refuses, the app does what it can by itself.
	if i := slices.IndexFunc(status.Phones, func(ph protocol.PushPhone) bool { return ph.ID == p.id }); i >= 0 && status.Phones[i].Problem == "" {
		p.cover(hub)
	} else {
		p.cover("")
	}
	return nil
}

func (p *phonePush) present(ctx context.Context, want pushWant) error {
	var status protocol.PushStatus
	if err := want.link.call(ctx, protocol.MethodPushPresence, protocol.PushPresenceParams{PhoneID: p.id, InFront: want.front}, &status); err != nil {
		return err
	}
	if len(status.Told) > 0 {
		p.asked(want.link.hub, status.Told)
	}
	return nil
}

// pushedMessage is what comes with a notification of a hub.
type pushedMessage struct {
	Link  string `json:"link"`
	Title string `json:"title"`
	Body  string `json:"body"`
}

func readPushed(data []byte) (m pushedMessage) {
	_ = json.Unmarshal(data, &m)
	return m
}

// arrived is called for one that arrives while the app is in front, where the
// system shows none. The app itself tells of what happens on the hub in use.
func (n *phoneNotifier) arrived(m pushedMessage) {
	if u, err := url.Parse(m.Link); err != nil || m.Title == "" || !n.active() || m.Link != "" && u.Query().Get("hub") == n.st.ActiveHub.ID {
		return
	}
	if m.Link == "" {
		m.Link = phonePushTestLink
	}
	n.post(func() {
		if err := n.show(m.Link, m.Title, "", m.Body); err != nil {
			log.Printf("nova mobile: notification: %v", err)
		}
	})
}

// pushed notes the requests that a hub told of, so that their notifications go
// once there is an answer. again has the open requests read again.
func (n *phoneNotifier) pushed(hub string, told []protocol.PushTold, again func()) {
	if hub != n.st.ActiveHub.ID {
		return
	}
	for _, t := range told {
		n.note(n.link(t.ThreadID), (protocol.RuntimeRequest{ID: t.RequestID, ThreadID: t.ThreadID}).Key())
	}
	again()
}
