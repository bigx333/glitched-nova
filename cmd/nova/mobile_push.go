package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"net/url"
	"slices"
	"strings"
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
	phonePushedKey   = "phone.push.questions"

	// phonePresentTime is by when an iPhone shows what the app was asked about.
	phonePresentTime = 4 * time.Second

	phonePushTestLink = "nova://settings/notifications" // what a tap on the hub's test opens
)

// pushCall calls a hub.
type pushCall func(ctx context.Context, method string, params, result any) error

// pushLink is one connection to the hub in use. There is one also before the
// app has connected, so that nothing calls that hub by another way.
type pushLink struct {
	hub  string
	call pushCall // nil while the app isn't connected
}

func (l *pushLink) up() bool { return l != nil && l.call != nil }

// phonePush has the hubs send this phone's notifications, so that they come
// also while the app is closed. Of a hub that sends, the app shows none by
// itself, in front or not. Of any other, it shows them all, as before: one
// without a key for that, or if Google or Apple can't reach this phone. Which of the two
// it is, only the hub's answer changes.
//
// Changes only say what is wanted now. run alone calls the hubs, one call after
// the other.
type phonePush struct {
	id, name, system string
	// The system's part. Neither runs on the UI thread. register is called only
	// while notifications are allowed, as it would ask for that.
	configure func(ctx context.Context, f protocol.PushFirebase) error
	register  func(ctx context.Context) (address string, err error)
	allowed   func() bool
	// dial calls a saved hub that may not be the one in use.
	dial func(hub string) (call pushCall, done func(), err error)
	// asked hears of the threads whose questions a hub sent to this phone. saved is
	// closed once the app has saved that.
	asked func(hub string, threads []string) (saved <-chan struct{})
	// problem hears why this phone can't take part, or "".
	problem  func(string)
	saveHubs func(map[string]pushHub)
	pause    time.Duration // before it calls again after an error

	wake chan struct{}

	mu      sync.Mutex
	want    pushWant
	forgets []forgottenHub
	// Those that may send to this phone. Only run changes them. Saving may wait
	// for the UI thread, so it isn't done under the lock.
	hubs map[string]pushHub

	// Only run uses these.
	project *protocol.PushFirebase // the app can have only one until it ends
	address string                 // what the hubs send to
	token   int                    // the pushWant.token that it is of
	done    pushWant               // what the hub in use knows
}

// pushHub is a hub that may send to this phone, as it is saved.
type pushHub struct {
	Project string `json:"project"`
	Address string `json:"address"` // a hash of the one that it has
	Sends   bool   `json:"sends"`   // as it last said
}

// phoneError is a reason that lies with this phone, not with the hub.
type phoneError struct{ error }

// pushWant is what the hub in use should know.
type pushWant struct {
	link  *pushLink
	on    bool // what the user chose
	may   bool // and the system allows it
	visit int  // counts how often the app came to the front, to ask the hub anew
	token int  // counts changes of the address
}

// forgottenHub can still be called, although it is no longer saved.
type forgottenHub struct {
	id   string
	call pushCall
	done func()
}

func newPhonePush(id string, hubs map[string]pushHub) *phonePush {
	p := &phonePush{id: id, name: "Phone", system: protocol.PushSystemAndroid, pause: 10 * time.Second, hubs: make(map[string]pushHub), wake: make(chan struct{}, 1)}
	maps.Copy(p.hubs, hubs)
	return p
}

// serve joins the app's parts.
func (p *phonePush) serve(n *phoneNotifier, m *MobileHubManager, b *clientBackend) {
	n.push, m.push = p, p
	p.allowed, p.dial = n.allowed, m.dialForPush
	if hub, err := m.store.Active(); err == nil {
		p.want.link = &pushLink{hub: hub.ID}
	}
	p.problem = func(why string) {
		n.dispatch(func() {
			if n.st.PhonePushProblem != why {
				n.st.PhonePushProblem = why
				n.st.Touch(state.DomainData)
			}
		})
	}
	p.asked = func(hub string, threads []string) <-chan struct{} {
		saved := make(chan struct{})
		if len(threads) == 0 {
			close(saved)
			return saved
		}
		n.dispatch(func() {
			defer close(saved)
			n.expect(hub, true, threads...)
			// Some may have an answer by now.
			b.askFor(protocol.HintEvent{Table: protocol.TableRuntimeRequests, Op: protocol.HintUpdate})
		})
		return saved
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

// sends reports whether a hub sends the notifications, so that the app shows
// none by itself.
func (p *phonePush) sends(hub string) bool {
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.hubs[hub].Sends
}

// forget has a hub that is no longer saved stop sending.
func (p *phonePush) forget(hub forgottenHub) {
	p.change(func(*pushWant) { p.forgets = append(p.forgets, hub) })
}

// leaveForgotten asks once: nobody can call that hub later.
func (p *phonePush) leaveForgotten(ctx context.Context, hub forgottenHub) {
	defer hub.done()
	if _, ok := p.hubs[hub.id]; !ok {
		return // It never sent any.
	}
	if err := p.within(ctx, func(ctx context.Context) error { return p.leave(ctx, hub.id, hub.call) }); err != nil {
		log.Printf("nova mobile: a forgotten hub may still send notifications: %v", err)
	}
	p.dropHub(hub.id)
}

// leave has a hub forget this phone. Before that, the app asks what it may still
// have to remove, as the hub forgets that too.
func (p *phonePush) leave(ctx context.Context, hub string, call pushCall) error {
	var status protocol.PushStatus
	me := protocol.PushPhoneParams{PhoneID: p.id}
	if err := call(ctx, protocol.MethodPushStatus, me, &status); err != nil {
		return err
	}
	select {
	case <-p.asked(hub, status.Asked):
	case <-ctx.Done():
		return ctx.Err()
	}
	return call(ctx, protocol.MethodPushUnregister, me, nil)
}

func (p *phonePush) setHub(hub string, now pushHub) {
	if p.hubs[hub] == now {
		return
	}
	p.mu.Lock()
	p.hubs[hub] = now
	p.mu.Unlock()
	p.saveHubs(maps.Clone(p.hubs))
}

func (p *phonePush) dropHub(hub string) {
	if _, ok := p.hubs[hub]; !ok {
		return
	}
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
			p.settle(ctx)
		}
	}
}

func (p *phonePush) settle(ctx context.Context) {
	p.mu.Lock()
	want, forgets := p.want, p.forgets
	p.forgets = nil
	p.mu.Unlock()
	for _, hub := range forgets {
		p.leaveForgotten(ctx, hub)
	}
	if !want.on {
		p.done = pushWant{}
		p.leaveAll(ctx)
		return
	}
	if !want.may {
		return
	}
	if want.link.up() && want != p.done {
		err := p.within(ctx, func(ctx context.Context) error { return p.join(ctx, want) })
		phone, here := errors.AsType[phoneError](err)
		switch {
		case err == nil:
			p.done = want
			p.problem("")
		case here:
			p.problem(phone.Error())
		case errors.Is(err, client.ErrNotConnected):
			return // The next connection asks, for all hubs.
		default:
			time.AfterFunc(p.pause, func() { p.change(func(*pushWant) {}) })
		}
		if err != nil {
			log.Printf("nova mobile: the hub's notifications: %v", err)
		}
	}
	p.renew(ctx, want)
}

func (p *phonePush) within(ctx context.Context, fn func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return fn(ctx)
}

// callSaved calls a saved hub: the one in use only by the app's connection, or not
// at all while that is down. Which one that is may have changed since settle began.
func (p *phonePush) callSaved(ctx context.Context, hub string, fn func(ctx context.Context, call pushCall) error) error {
	p.mu.Lock()
	link := p.want.link
	p.mu.Unlock()
	return p.within(ctx, func(ctx context.Context) error {
		if link != nil && link.hub == hub {
			if !link.up() {
				return client.ErrNotConnected
			}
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
func (p *phonePush) leaveAll(ctx context.Context) {
	for hub := range maps.Clone(p.hubs) {
		err := p.callSaved(ctx, hub, func(ctx context.Context, call pushCall) error { return p.leave(ctx, hub, call) })
		if err != nil && !errors.Is(err, client.ErrHubNotFound) {
			if !errors.Is(err, client.ErrNotConnected) {
				log.Printf("nova mobile: a hub still sends notifications: %v", err)
			}
			continue
		}
		p.dropHub(hub)
	}
}

// join registers this phone with the hub in use, or leaves it if that can't
// send.
func (p *phonePush) join(ctx context.Context, want pushWant) error {
	hub, call := want.link.hub, want.link.call
	var status protocol.PushStatus
	err := call(ctx, protocol.MethodPushStatus, nil, &status)
	if _, answered := errors.AsType[*protocol.RPCError](err); err != nil && (!answered || worthAskingAgain(err)) {
		return err
	}
	if err != nil { // It is older, or doesn't let this phone.
		p.dropHub(hub)
		return nil
	}
	if project := p.projectOf(status); project != nil && p.project == nil {
		if err := p.configure(ctx, *project); err != nil {
			return phoneError{err}
		}
		p.project = project
	}
	if !p.fits(status) {
		return p.quit(ctx, hub, call, status)
	}
	if err := p.locate(ctx, want); err != nil {
		return err
	}
	return p.enroll(ctx, hub, call)
}

// quit leaves a hub that can't send to the phone's address.
func (p *phonePush) quit(ctx context.Context, hub string, call pushCall, status protocol.PushStatus) error {
	if _, ok := p.hubs[hub]; ok {
		if err := p.leave(ctx, hub, call); err != nil {
			return err
		}
		p.dropHub(hub)
	}
	if p.projectOf(status) != nil {
		return phoneError{errors.New("another Firebase project is in use until the app is started again")}
	}
	return nil
}

// projectOf returns what the phone's address has to be of for the hub to send to
// it, or nil if the hub has no key for that. An iPhone has one address for all
// hubs with a key for Apple.
func (p *phonePush) projectOf(status protocol.PushStatus) *protocol.PushFirebase {
	if p.system != protocol.PushSystemIOS {
		return status.Firebase
	}
	if status.Apple == nil || status.Apple.Problem != "" {
		return nil
	}
	return &protocol.PushFirebase{ProjectID: "Apple"}
}

// fits reports whether the hub can send to the phone's address.
func (p *phonePush) fits(status protocol.PushStatus) bool {
	project := p.projectOf(status)
	return p.project != nil && project != nil && *p.project == *project
}

// noteID is the system's ID of a notification that a hub sent.
func (p *phonePush) noteID(link string) string {
	if p != nil && p.system == protocol.PushSystemIOS {
		return notice.AppleID(link)
	}
	return link
}

// locate gets the phone's address.
func (p *phonePush) locate(ctx context.Context, want pushWant) error {
	if !p.allowed() {
		return errors.New("the system no longer allows them")
	}
	address, err := p.register(ctx)
	if errors.Is(err, context.DeadlineExceeded) {
		err = errors.New("it got no address in time")
	}
	if err != nil {
		return phoneError{err}
	}
	p.address, p.token = address, want.token
	return nil
}

// renew gives the phone's address to the hubs that have an old one. One that
// can't be reached gets it after a later change.
func (p *phonePush) renew(ctx context.Context, want pushWant) {
	if p.project == nil {
		return // The app has no address yet.
	}
	if p.token != want.token {
		if err := p.within(ctx, func(ctx context.Context) error { return p.locate(ctx, want) }); err != nil {
			log.Printf("nova mobile: the phone's address: %v", err)
			return
		}
	}
	for hub, h := range maps.Clone(p.hubs) {
		if h.Project != p.project.ProjectID || h.Address == hashOf(p.address) {
			continue
		}
		if err := p.callSaved(ctx, hub, func(ctx context.Context, call pushCall) error { return p.enroll(ctx, hub, call) }); err != nil && !errors.Is(err, client.ErrNotConnected) {
			log.Printf("nova mobile: a hub has an old address of this phone: %v", err)
		}
	}
}

// enroll gives a hub the phone's address. What the hub answers says whether it
// sends. While Google or Apple refuses, the app does what it can by itself.
func (p *phonePush) enroll(ctx context.Context, hub string, call pushCall) error {
	// It is saved first, as the answer may get lost, but not yet with the address.
	// If the user turns notifications off from here on, leaveAll finds it, also
	// after the app was started again.
	p.setHub(hub, pushHub{Project: p.project.ProjectID, Address: "?", Sends: p.hubs[hub].Sends})
	p.mu.Lock()
	on := p.want.on
	p.mu.Unlock()
	if !on {
		return errors.New("that is no longer wanted")
	}
	var status protocol.PushStatus
	if err := call(ctx, protocol.MethodPushRegister, protocol.PushRegisterParams{
		PhoneID: p.id, Name: p.name, System: p.system, Token: p.address, HubRef: hub,
	}, &status); err != nil {
		return err
	}
	if !p.fits(status) { // It has changed since the phone asked.
		return p.quit(ctx, hub, call, status)
	}
	sends := slices.ContainsFunc(status.Phones, func(ph protocol.PushPhone) bool { return ph.ID == p.id && ph.Problem == "" })
	p.setHub(hub, pushHub{Project: p.project.ProjectID, Address: hashOf(p.address), Sends: sends})
	p.asked(hub, status.Asked)
	return nil
}

func hashOf(address string) string {
	sum := sha256.Sum256([]byte(address))
	return hex.EncodeToString(sum[:8])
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

// arrived is called on Android for one that arrives while the app is in front, as
// the system leaves it to the app.
func (n *phoneNotifier) arrived(m pushedMessage) {
	n.dispatch(func() {
		if m.Title == "" || !n.active() || !n.presents(m) {
			return
		}
		n.post(func() {
			if err := n.show(cmp.Or(m.Link, phonePushTestLink), m.Title, "", m.Body); err != nil {
				log.Printf("nova mobile: notification: %v", err)
			}
			n.recheck(m)
		})
	})
}

// present is what an iPhone asks for one that arrives while the app is in front.
// It has shown it after the time shown, and only then can the app remove it.
func (n *phoneNotifier) present(m pushedMessage, shown time.Duration) bool {
	if !n.presents(m) {
		return false
	}
	time.AfterFunc(shown, func() { n.recheck(m) })
	return true
}

// recheck asks for the hub's list after a question is shown, as that may have an
// answer by now.
func (n *phoneNotifier) recheck(m pushedMessage) {
	if hub, thread, asks := m.about(); asks {
		n.push.asked(hub, []string{thread})
	}
}

// about is what the link of a hub's notification names.
func (m pushedMessage) about() (hub, thread string, asks bool) {
	u, err := url.Parse(m.Link)
	if err != nil {
		return "", "", false
	}
	hub, thread = u.Query().Get("hub"), strings.TrimPrefix(u.Path, "/")
	return hub, thread, m.Link == notice.PushLink(thread, hub, true)
}

// presents reports whether to show a notification of a hub while the app is in
// front: not if the page shows what it is about. An iPhone asks this also about
// the app's own, which have no link in them.
func (n *phoneNotifier) presents(m pushedMessage) bool {
	if m.Link == "" {
		return true
	}
	hub, thread, asks := m.about()
	return thread != "" && n.active() && (hub != n.st.ActiveHub.ID || n.hidden ||
		!(asks && strings.HasPrefix(n.st.CardOnScreen(), thread+"/") || !asks && n.sh.OnScreenThreadID(n.st) == thread))
}

// pushedQuestion is a thread whose question a hub has sent to this phone.
type pushedQuestion struct {
	Thread string `json:"thread"`
	relist bool   // The app may not know of its latest question yet.
}

// expect notes that the phone may show questions of a hub's threads.
func (n *phoneNotifier) expect(hub string, relist bool, threads ...string) {
	was := maps.Clone(n.pushed)
	if n.pushed == nil {
		n.pushed = make(map[string]pushedQuestion)
	}
	for _, thread := range threads {
		id := notice.PushLink(thread, hub, true)
		n.pushed[id] = pushedQuestion{thread, relist || n.pushed[id].relist}
	}
	if len(n.pushed) != len(was) {
		n.savePushed(maps.Clone(n.pushed))
	}
}

// forgetPushed removes the hub's notifications of threads that ask nothing any
// more, as forgetAnswered does with the app's own.
func (n *phoneNotifier) forgetPushed(listed func(threadID string) bool) {
	asks := func(thread string) bool {
		return slices.ContainsFunc(n.st.ActiveRequests[thread], func(r protocol.RuntimeRequest) bool { return r.Status == protocol.RequestStatusPending })
	}
	var over []string
	for id, q := range n.pushed {
		if id != notice.PushLink(q.Thread, n.st.ActiveHub.ID, true) {
			continue // Of another hub.
		}
		if listed(q.Thread) {
			q.relist = false
			n.pushed[id] = q
		} else if q.relist || len(n.st.ActiveRequests[q.Thread]) == 0 {
			continue
		}
		if !asks(q.Thread) {
			over = append(over, id)
		}
	}
	if len(over) == 0 {
		return
	}
	n.post(func() {
		for _, id := range over {
			n.remove(n.push.noteID(id))
		}
		// Forgotten only now: the system may end the app before they are gone.
		n.dispatch(func() {
			for _, id := range over {
				if q := n.pushed[id]; !q.relist && !asks(q.Thread) { // It hasn't asked again.
					delete(n.pushed, id)
				}
			}
			n.savePushed(maps.Clone(n.pushed))
		})
	})
}
