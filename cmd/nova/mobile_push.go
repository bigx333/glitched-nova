package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"net/url"
	"slices"
	"sync"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/notice"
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
// Changes only say what is wanted now. run alone calls the hubs, one call after
// the other. What a hub answers, and not what the app told it, says whether it
// sends.
type phonePush struct {
	id, name string
	// The system's part. Neither runs on the UI thread. register is called only
	// while notifications are allowed, as it would ask for that.
	configure func(ctx context.Context, f protocol.PushFirebase) error
	register  func(ctx context.Context) (token string, err error)
	allowed   func() bool
	// dial calls a saved hub that may not be the one in use.
	dial func(hub string) (call pushCall, done func(), err error)
	// told hears what a hub sent to this phone until the app came to the front,
	// as want says, also if that is nothing.
	told func(want pushWant, status protocol.PushStatus)
	// changed is called as the app may leave the notifications to the hub in
	// use, or no longer.
	changed func()
	// problem hears why this phone can't take part, or "".
	problem  func(string)
	saveHubs func(map[string]pushHub)
	overlap  time.Duration
	pause    time.Duration // before it calls again after an error

	wake chan struct{}

	mu      sync.Mutex
	want    pushWant
	forgets []forgottenHub
	through map[string]int64 // PushStatus.ToldTo by hub, to be saved
	covered string           // the hub in use, if it sends
	away    time.Time        // since when it knows that the app isn't in front
	left    int              // the pushWant.visit after which that is
	heard   pushWant         // the last one that told was called for
	renews  func()           // stops renew, as there is something to do

	// Those that may send to this phone. Only run changes them. Saving may wait
	// for the UI thread, so it isn't done under the lock.
	hubs map[string]pushHub

	// Only run uses these.
	firebase *protocol.PushFirebase // the app can have only one until it ends
	address  string                 // what the hubs send to
	token    int                    // the pushWant.token that it is of
	done     pushWant               // what the hub knows
}

// pushOverlap is how long the app still shows notifications itself after the hub
// knows that it isn't in front. The hub sent none for what happened just before,
// which may reach the app only now. Both show the same one.
const pushOverlap = 5 * time.Second

// pushHub is a hub that may send to this phone, as it is saved.
type pushHub struct {
	Project string `json:"project"`
	Address string `json:"address"`          // a hash of the one that it has
	ToldTo  int64  `json:"toldTo,omitempty"` // see protocol.PushStatus
}

// phoneError is a reason that lies with this phone, not with the hub.
type phoneError struct{ error }

// pushWant is what the hub in use should know.
type pushWant struct {
	link  *pushLink
	on    bool // what the user chose
	may   bool // and the system allows it
	front bool
	visit int // counts how often the app left the front
	token int // counts changes of the address
}

// forgottenHub can still be called, although it is no longer saved.
type forgottenHub struct {
	id   string
	call pushCall
	done func()
}

func newPhonePush(id string, hubs map[string]pushHub) *phonePush {
	p := &phonePush{id: id, name: "Phone", overlap: pushOverlap, pause: 10 * time.Second, hubs: make(map[string]pushHub), through: make(map[string]int64), wake: make(chan struct{}, 1)}
	maps.Copy(p.hubs, hubs)
	return p
}

// serve joins the app's parts.
func (p *phonePush) serve(n *phoneNotifier, m *MobileHubManager, b *clientBackend) {
	n.push, m.push = p, p
	p.allowed, p.dial = n.allowed, m.dialForPush
	p.changed = func() { n.dispatch(n.hold) }
	p.problem = func(why string) {
		n.dispatch(func() {
			if n.st.PhonePushProblem != why {
				n.st.PhonePushProblem = why
				n.st.Touch(state.DomainData)
			}
		})
	}
	p.told = func(want pushWant, status protocol.PushStatus) {
		n.dispatch(func() {
			hub := want.link.hub
			for _, t := range status.Told {
				request := ""
				if t.RequestID != "" {
					request = (protocol.RuntimeRequest{ID: t.RequestID, ThreadID: t.ThreadID}).Key()
				}
				// The app's own since then has taken its place.
				if id := notice.ThreadLink(t.ThreadID, hub); !n.fresh[id] {
					n.note(id, request)
				}
			}
			p.change(func(*pushWant) {
				p.heard = want
				if len(status.Told) > 0 {
					p.through[hub] = status.ToldTo
				}
			})
			if p.sender(hub) { // Some may have an answer by now.
				b.askFor(protocol.HintEvent{Table: protocol.TableRuntimeRequests, Op: protocol.HintUpdate})
			}
		})
	}
}

// change notes what is wanted now.
func (p *phonePush) change(fn func(w *pushWant)) {
	if p == nil {
		return
	}
	p.mu.Lock()
	was := p.want.front
	fn(&p.want)
	if was && !p.want.front {
		p.want.visit++
	}
	if p.renews != nil {
		p.renews()
	}
	p.mu.Unlock()
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// covers reports whether a hub sends to this phone while the app isn't in front.
func (p *phonePush) covers(hub string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return hub != "" && p.covered == hub
}

// sender reports whether a hub may have sent something to this phone.
func (p *phonePush) sender(hub string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	_, ok := p.hubs[hub]
	return ok
}

// knows reports whether the app knows what a hub has it show: that hub sends
// nothing, or has told all since the app is in front.
func (p *phonePush) knows(hub string) bool {
	if !p.sender(hub) {
		return true
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.want.front && p.heard.link != nil && p.heard.link == p.want.link && p.heard.visit == p.want.visit
}

// sends reports whether a hub sends what happens now, so that the app needn't
// show it.
func (p *phonePush) sends(hub string) bool {
	if !p.covers(hub) {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.away.IsZero() && p.left == p.want.visit && time.Since(p.away) >= p.overlap
}

// cover notes whether the hub in use sends, or "" for none, and what it knows of
// the app.
func (p *phonePush) cover(hub string, want pushWant) {
	p.mu.Lock()
	was := p.covered
	p.covered = hub
	if hub == "" || want.front || was != hub || p.left != want.visit {
		p.away = time.Time{}
	}
	if hub != "" && !want.front && p.away.IsZero() {
		p.away, p.left = time.Now(), want.visit
		time.AfterFunc(p.overlap, p.changed)
	}
	p.mu.Unlock()
	if was != "" && hub == "" {
		p.changed()
	}
}

// forget has a hub that is no longer saved stop sending.
func (p *phonePush) forget(hub forgottenHub) {
	p.change(func(*pushWant) { p.forgets = append(p.forgets, hub) })
}

// leaveForgotten asks once: nobody can call that hub later.
func (p *phonePush) leaveForgotten(ctx context.Context, hub forgottenHub) {
	defer hub.done()
	if _, sends := p.hubs[hub.id]; !sends {
		return
	}
	if err := p.within(ctx, func(ctx context.Context) error { return p.leave(ctx, hub.call) }); err != nil {
		log.Printf("nova mobile: a forgotten hub may still send notifications: %v", err)
	}
	p.dropHub(hub.id)
}

func (p *phonePush) leave(ctx context.Context, call pushCall) error {
	return call(ctx, protocol.MethodPushUnregister, protocol.PushPhoneParams{PhoneID: p.id}, nil)
}

func (p *phonePush) setHub(hub string, fn func(h *pushHub)) {
	was := p.hubs[hub]
	now := was
	if fn(&now); now != was {
		p.mu.Lock()
		p.hubs[hub] = now
		p.mu.Unlock()
		p.saveHubs(maps.Clone(p.hubs))
	}
}

func (p *phonePush) dropHub(hub string) {
	p.mu.Lock()
	delete(p.hubs, hub)
	p.mu.Unlock()
	p.saveHubs(maps.Clone(p.hubs))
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
		want, forgets, through := p.want, p.forgets, maps.Clone(p.through)
		p.forgets = nil
		clear(p.through)
		p.mu.Unlock()
		for hub, to := range through {
			if _, ok := p.hubs[hub]; ok {
				p.setHub(hub, func(h *pushHub) { h.ToldTo = to })
			}
		}
		for _, hub := range forgets {
			p.leaveForgotten(ctx, hub)
		}
		p.settle(ctx, want)
		if want.on && want.may {
			p.renew(ctx, want)
		}
	}
}

func (p *phonePush) settle(ctx context.Context, want pushWant) {
	switch {
	case !want.on:
		p.cover("", want)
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
			p.cover("", want)
			p.done = pushWant{}
			if _, ok := errors.AsType[phoneError](err); !ok { // That takes a change.
				time.AfterFunc(p.pause, func() { p.change(func(*pushWant) {}) })
			}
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

// callSaved calls a saved hub.
func (p *phonePush) callSaved(ctx context.Context, hub string, link *pushLink, fn func(ctx context.Context, call pushCall) error) error {
	return p.within(ctx, func(ctx context.Context) error {
		if link != nil && link.hub == hub {
			return fn(ctx, link.call)
		}
		call, done, err := p.dial(hub)
		if err != nil {
			return err
		}
		defer done()
		return fn(ctx, call)
	})
}

// leaveAll has no hub send any more. One that doesn't answer is asked again at the
// next change, also after the app was started again.
func (p *phonePush) leaveAll(ctx context.Context, link *pushLink) {
	for hub := range maps.Clone(p.hubs) {
		if err := p.callSaved(ctx, hub, link, p.leave); err != nil && !errors.Is(err, client.ErrHubNotFound) {
			log.Printf("nova mobile: a hub still sends notifications: %v", err)
			continue
		}
		p.dropHub(hub)
	}
}

// join tells the hub in use about this phone.
func (p *phonePush) join(ctx context.Context, want pushWant) error {
	hub, call := want.link.hub, want.link.call
	// First what the user sees, so that the hub sends nothing for that.
	var status protocol.PushStatus
	err := call(ctx, protocol.MethodPushPresence, protocol.PushPresenceParams{PhoneID: p.id, InFront: want.front, ToldTo: p.hubs[hub].ToldTo}, &status)
	if err != nil && !worthAskingAgain(err) {
		p.cover("", want) // It is older, or doesn't let this phone.
		if want.front {
			p.told(want, status)
		}
		return nil
	}
	if err != nil {
		return err
	}
	if want.front { // Otherwise there may be more to come.
		p.told(want, status)
	}
	if status.Firebase == nil {
		p.cover("", want)
		return nil
	}
	if _, listed := p.listed(status); listed && want.link == p.done.link && want.token == p.done.token && p.fits(status) {
		p.judge(status, want)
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
	if err := p.locate(ctx, want); err != nil {
		return err
	}
	if status, err = p.enroll(ctx, hub, call, want.link); err != nil {
		return err
	}
	p.judge(status, want)
	return nil
}

// locate gets the phone's address.
func (p *phonePush) locate(ctx context.Context, want pushWant) error {
	if !p.allowed() {
		return errors.New("the system no longer allows them")
	}
	address, err := p.register(ctx)
	if err != nil {
		return phoneError{err}
	}
	p.address, p.token = address, want.token
	return nil
}

// renew gives the phone's address to the hubs that have an old one. It is called
// after each change, so a hub that can't be reached gets it later, and stops for
// the next one, as that matters more.
func (p *phonePush) renew(ctx context.Context, want pushWant) {
	if p.firebase == nil {
		return // The app has no address yet.
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	p.mu.Lock()
	stop := p.want != want
	p.renews = cancel
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.renews = nil
		p.mu.Unlock()
	}()
	if stop {
		return
	}
	if p.token != want.token {
		if err := p.within(ctx, func(ctx context.Context) error { return p.locate(ctx, want) }); err != nil {
			log.Printf("nova mobile: the phone's address: %v", err)
			return
		}
	}
	for hub, h := range maps.Clone(p.hubs) {
		if h.Project != p.firebase.ProjectID || h.Address == hashOf(p.address) || ctx.Err() != nil {
			continue
		}
		if err := p.callSaved(ctx, hub, want.link, func(ctx context.Context, call pushCall) error {
			_, err := p.enroll(ctx, hub, call, want.link)
			return err
		}); err != nil {
			log.Printf("nova mobile: a hub has an old address of this phone: %v", err)
		}
	}
}

// enroll gives a hub the phone's address, unless the user has changed their
// mind, or the hub in use, since link was it.
func (p *phonePush) enroll(ctx context.Context, hub string, call pushCall, link *pushLink) (status protocol.PushStatus, err error) {
	// It is saved first, as the answer may get lost, but not yet with the address.
	// If the user turns notifications off from here on, leaveAll finds it, also
	// after the app was started again.
	p.setHub(hub, func(h *pushHub) { h.Project, h.Address = p.firebase.ProjectID, "?" })
	p.mu.Lock()
	still := p.want.on && p.want.link == link
	p.mu.Unlock()
	if !still {
		return status, errors.New("that is no longer wanted")
	}
	err = call(ctx, protocol.MethodPushRegister, protocol.PushRegisterParams{
		PhoneID: p.id, Name: p.name, System: protocol.PushSystemAndroid, Token: p.address, HubRef: hub,
	}, &status)
	if err == nil {
		p.setHub(hub, func(h *pushHub) { h.Address = hashOf(p.address) })
	}
	return status, err
}

func hashOf(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:8])
}

func (p *phonePush) listed(status protocol.PushStatus) (me protocol.PushPhone, ok bool) {
	i := slices.IndexFunc(status.Phones, func(ph protocol.PushPhone) bool { return ph.ID == p.id })
	if i < 0 {
		return me, false
	}
	return status.Phones[i], true
}

// fits reports whether the phone's address is of the hub's Firebase project.
func (p *phonePush) fits(status protocol.PushStatus) bool {
	return p.firebase != nil && status.Firebase != nil && *p.firebase == *status.Firebase
}

// judge notes whether the hub sends. While Google refuses, the app does what it
// can by itself.
func (p *phonePush) judge(status protocol.PushStatus, want pushWant) {
	hub := want.link.hub
	if me, listed := p.listed(status); !listed || me.Problem != "" || !p.fits(status) {
		hub = ""
	}
	p.cover(hub, want)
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
