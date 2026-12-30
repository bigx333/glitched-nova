//go:build !android && !ios

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/push/fakegoogle"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
)

func startPushHub(t *testing.T) (*server.Server, *fakegoogle.Server) {
	t.Helper()
	google := fakegoogle.New(t)
	hub, err := server.New(server.Config{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", PushGoogle: google.URL, Registry: provider.NewRegistry(provider.NewMockAdapter())})
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
	return hub, google
}

// pushedPhone is the phone app with a fake Android.
type pushedPhone struct {
	phoneApp
	n          *phoneNotifier
	notes      chan phoneNote
	allowed    atomic.Bool
	held       atomic.Int32
	registered atomic.Int32 // how often the app asked Google for its address
	noGoogle   atomic.Bool
	ending     atomic.Bool // the app ends before it notes what the hub sent
	lost       atomic.Int32
	hubs       atomic.Pointer[map[string]pushHub]
	address    atomic.Pointer[string]
}

func newPushedPhone(t *testing.T, hubs map[string]*server.Server, active string) *pushedPhone {
	t.Helper()
	p := &pushedPhone{phoneApp: newPhoneApp(t, func(*http.Request) {}, hubs, active), notes: make(chan phoneNote, 32)}
	p.allowed.Store(true)
	p.n = &phoneNotifier{
		st: p.st, sh: mobile.NewShell(),
		allowed: p.allowed.Load,
		ask:     func() bool { t.Error("the user is asked again"); return false },
		show: func(id, title, subtitle, body string) error {
			p.notes <- phoneNote{id, title, subtitle, body}
			return nil
		},
		remove:      func(id string) { p.notes <- phoneNote{id: id} },
		saveOpen:    func(map[string]string) {},
		save:        func(bool) {},
		keepRunning: func(string) func() { p.held.Add(1); return func() { p.held.Add(-1) } },
		dispatch:    p.ui.run,
	}
	p.address.Store(new("address"))
	push := newPhonePush("phone-1", nil)
	push.overlap = 100 * time.Millisecond
	push.pause = 50 * time.Millisecond
	push.configure = func(_ context.Context, f protocol.PushFirebase) error {
		if f.ProjectID == "" {
			t.Error("Firebase without its values")
		}
		return nil
	}
	push.register = func(context.Context) (string, error) {
		p.registered.Add(1)
		if !p.allowed.Load() {
			t.Error("Google's part would ask the user again")
		}
		if p.noGoogle.Load() {
			return "", errors.New("no Google services")
		}
		return *p.address.Load(), nil
	}
	push.saveHubs = func(hubs map[string]pushHub) { p.hubs.Store(&hubs) }
	push.serve(p.n, p.MobileHubManager, p.backend)
	told := push.told
	push.told = func(want pushWant, status protocol.PushStatus) {
		if len(status.Told) > 0 && p.ending.Load() {
			p.lost.Add(1)
			return
		}
		told(want, status)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go push.run(ctx)
	p.backend.setPhoneNotifier(p.n)
	p.ui.run(func() { p.n.start(true, true) })
	if err := p.start(t); err != nil {
		t.Fatal(err)
	}
	return p
}

func (p *pushedPhone) note(t *testing.T, when string) phoneNote {
	t.Helper()
	select {
	case n := <-p.notes:
		return n
	case <-time.After(10 * time.Second):
		t.Fatalf("%s: the phone shows nothing", when)
	}
	return phoneNote{}
}

// known waits until the hub that sends knows where the app is.
func (p *pushedPhone) known(t *testing.T, hub string, front bool) {
	t.Helper()
	within(t, fmt.Sprintf("the hub knows that the app is in front: %v", front), func() bool {
		p.n.push.mu.Lock()
		defer p.n.push.mu.Unlock()
		return p.n.push.covered == hub && p.n.push.away.IsZero() == front
	})
}

func (p *pushedPhone) quiet(t *testing.T, when string) {
	t.Helper()
	select {
	case n := <-p.notes:
		t.Fatalf("%s: the phone itself shows %+v", when, n)
	case <-time.After(300 * time.Millisecond):
	}
}

func phonesOf(t *testing.T, hub *server.Server) (ids []string) {
	t.Helper()
	phones, err := hub.Store().PushPhones(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, ph := range phones {
		ids = append(ids, ph.ID)
	}
	return ids
}

func within(t *testing.T, what string, cond func() bool) {
	t.Helper()
	(&lockedUI{}).eventually(t, what, cond)
}

func TestHubSendsWhatThePhoneCannotShow(t *testing.T) {
	ctx := t.Context()
	hub, google := startPushHub(t)
	id := hostOf(hub)
	p := newPushedPhone(t, map[string]*server.Server{id: hub}, id)
	app := dialDaemon(t, hub, id)
	project := protocol.ProjectCreateParams{Name: "p", RootPath: t.TempDir()}
	if err := app.Call(ctx, protocol.MethodProjectCreate, project, nil); err != nil {
		t.Fatal(err)
	}
	th, err := app.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Deploy", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	asked := 0
	ask := func() protocol.RuntimeRequest {
		t.Helper()
		asked++
		r, err := app.RequestCreate(ctx, protocol.RequestCreateParams{ThreadID: th.ID, Kind: protocol.RequestKindClarify, Title: fmt.Sprint("Ship it? ", asked)})
		if err != nil {
			t.Fatal(err)
		}
		return *r
	}
	link := "nova://thread/" + th.ID + "?hub=" + strings.ReplaceAll(id, ":", "%3A")
	suspend := func() { p.ui.run(p.n.suspend) }
	resume := func() { p.ui.run(p.n.resume) }
	done := func(r protocol.RuntimeRequest) {
		t.Helper()
		within(t, "the hub is done with it", func() bool {
			rows, err := hub.Store().ReadQuery(ctx, `SELECT 1 FROM push_outbox WHERE request_id = ? AND done_at IS NOT NULL`, r.ID)
			return err == nil && len(rows.Values) == 1
		})
	}

	// Without a key all is as before.
	p.ui.eventually(t, "the thread is listed", func() bool { _, ok := p.st.FindThread(th.ID); return ok })
	works := func() {
		p.st.Threads = append(p.st.Threads, protocol.Thread{ID: "works", Status: protocol.ThreadStatusWorking})
	}
	p.ui.run(works)
	suspend()
	if p.held.Load() != 1 {
		t.Error("without a key the app doesn't stay for the agent")
	}
	oldest := ask()
	if n := p.note(t, "without a key"); n.id != link || n.title != "Nova needs your input" || !strings.Contains(n.body, "Ship it?") {
		t.Fatalf("without a key: %+v", n)
	}
	if n := p.registered.Load(); n != 0 || len(phonesOf(t, hub)) != 0 {
		t.Fatalf("without a key the app asked Google %d times", n)
	}

	// With one, the app takes part once it is back.
	if err := app.Call(ctx, protocol.MethodPushSetKeys, google.Keys(), nil); err != nil {
		t.Fatal(err)
	}
	p.noGoogle.Store(true)
	resume()
	p.ui.eventually(t, "the settings say why", func() bool { return strings.Contains(p.st.PhonePushProblem, "no Google services") })
	if p.n.push.covers(id) || len(phonesOf(t, hub)) != 0 {
		t.Error("a phone without Google's services")
	}
	p.noGoogle.Store(false)
	suspend()
	resume()
	p.known(t, id, true)
	if !slices.Equal(phonesOf(t, hub), []string{"phone-1"}) || !p.n.push.covers(id) {
		t.Fatalf("the hub has the phones %q", phonesOf(t, hub))
	}
	p.ui.eventually(t, "that is over", func() bool { return p.st.PhonePushProblem == "" })

	// In front the app shows it itself, and otherwise the hub does.
	first := ask()
	if n := p.note(t, "in front"); n.id != link {
		t.Fatalf("in front: %+v", n)
	}
	done(first)
	p.ui.run(func() {
		works()
		p.n.suspend()
	})
	if p.held.Load() != 1 {
		t.Error("the app doesn't stay until the hub sends")
	}
	p.known(t, id, false)
	within(t, "the app leaves it to the hub", func() bool { return p.held.Load() == 0 && p.n.push.sends(id) })
	if got := google.Take(); len(got) != 0 {
		t.Errorf("sent for what the app shows: %q", got)
	}
	last := ask()
	var sent []string
	within(t, "the hub sends it", func() bool { sent = append(sent, google.Take()...); return len(sent) > 0 })
	if len(sent) != 1 || !strings.Contains(sent[0], link) {
		t.Errorf("sent %q", sent)
	}
	p.quiet(t, "while the hub sends")
	// The hub's has taken the place of the first one.
	answer := func(r protocol.RuntimeRequest) {
		t.Helper()
		if err := hub.Store().DismissRuntimeRequest(ctx, r.ID); err != nil {
			t.Fatal(err)
		}
		p.backend.askFor(protocol.HintEvent{Table: protocol.TableRuntimeRequests, Op: protocol.HintUpdate})
	}
	answer(first)
	p.quiet(t, "after an answer to the one before")

	// A newer one that wasn't sent doesn't hide it.
	done(last)
	google.Refuse(400, "", "")
	refused := ask()
	done(refused)
	p.ui.eventually(t, "the app heard of it", func() bool {
		return slices.ContainsFunc(p.st.ActiveRequests[th.ID], func(r protocol.RuntimeRequest) bool { return r.ID == refused.ID })
	})
	google.Refuse(0, "", "")

	// The app was ended meanwhile, so it doesn't know what the hub sent, and it
	// ends again before it has noted that. The question's notification still goes
	// once there is an answer.
	p.ui.run(func() { clear(p.n.open) })
	p.ending.Store(true)
	resume()
	within(t, "the hub tells what it sent", func() bool { return p.lost.Load() == 1 })
	p.ending.Store(false)
	p.n.push.change(func(w *pushWant) { w.token++ })
	p.ui.eventually(t, "the app knows what it shows", func() bool { return p.n.open[link] == last.Key() })
	for len(p.notes) > 0 {
		<-p.notes
	}
	answer(last)
	p.quiet(t, "while the thread asks something else")
	answer(oldest)
	answer(refused)
	if n := p.note(t, "after the answer"); n != (phoneNote{id: link}) {
		t.Errorf("after the answer: %+v", n)
	}
	within(t, "the app is through with them", func() bool { return (*p.hubs.Load())[id].ToldTo > 0 })

	// What the hub tells late doesn't count for the app's own since then.
	own := ask()
	p.note(t, "in front again")
	p.n.push.mu.Lock()
	want := p.n.push.want
	p.n.push.mu.Unlock()
	p.n.push.told(want, protocol.PushStatus{Told: []protocol.PushTold{{ThreadID: th.ID, RequestID: last.ID}}, ToldTo: 1})
	p.ui.run(func() {
		if got := p.n.open[link]; got != own.Key() {
			t.Errorf("the app shows %q, and thinks it is %q", own.Key(), got)
		}
	})

	// While Google refuses, the hub doesn't count. Its test is a success.
	if err := app.Call(ctx, protocol.MethodPushTest, protocol.PushPhoneParams{PhoneID: "phone-1"}, nil); err != nil {
		t.Fatal(err)
	}
	if p.n.push.covers(id) {
		t.Error("the app relies on a hub that Google refuses")
	}
	suspend()
	p.known(t, id, false)
	resume()
	p.known(t, id, true)

	// The key goes while the app is in front, so all is as before.
	if err := app.Call(ctx, protocol.MethodPushRemoveKeys, nil, nil); err != nil {
		t.Fatal(err)
	}
	p.ui.run(works)
	suspend()
	p.ui.eventually(t, "the app stays itself", func() bool { return !p.n.push.covers(id) && p.held.Load() == 1 })
	if err := app.Call(ctx, protocol.MethodPushSetKeys, google.Keys(), nil); err != nil {
		t.Fatal(err)
	}
	resume()
	p.known(t, id, true)

	// The switch, off and on.
	p.ui.run(func() { p.n.set(false) })
	within(t, "the hub forgets the phone", func() bool { return len(phonesOf(t, hub)) == 0 })
	p.ui.run(func() { p.n.set(true) })
	within(t, "the hub knows it again", func() bool { return len(phonesOf(t, hub)) == 1 })

	// The app forgets the hub.
	if err := p.RemoveHub(ctx, id); err != nil {
		t.Fatal(err)
	}
	within(t, "the forgotten hub forgets the phone", func() bool { return len(phonesOf(t, hub)) == 0 && len(*p.hubs.Load()) == 0 })
}

// A hub that isn't in use sends too, until the user turns notifications off.
func TestPhoneLeavesAllHubs(t *testing.T) {
	a, google := startPushHub(t)
	b, _ := startPushHub(t)
	for _, hub := range []*server.Server{a, b} {
		if err := dialDaemon(t, hub, hostOf(hub)).Call(t.Context(), protocol.MethodPushSetKeys, google.Keys(), nil); err != nil {
			t.Fatal(err)
		}
	}
	p := newPushedPhone(t, map[string]*server.Server{hostOf(a): a, hostOf(b): b}, hostOf(a))
	within(t, "the first hub knows the phone", func() bool { return len(phonesOf(t, a)) == 1 })
	if err := p.SwitchHub(t.Context(), hostOf(b)); err != nil {
		t.Fatal(err)
	}
	within(t, "both know it", func() bool { return p.n.push.covers(hostOf(b)) && len(phonesOf(t, a)) == 1 })

	// What the other hub sends while the app is in front, only the app can show.
	p.ui.run(func() {
		p.n.arrived(pushedMessage{Link: "nova://thread/t?hub=" + hostOf(b), Title: "Turn completed"})
		p.n.arrived(pushedMessage{Link: "nova://thread/t?hub=" + hostOf(a), Title: "Run failed"})
		p.n.arrived(pushedMessage{Title: "Notifications from your hub work"})
	})
	if n := p.note(t, "the other hub"); n.title != "Run failed" {
		t.Errorf("the other hub: %+v", n)
	}
	if n := p.note(t, "the test"); n.id != phonePushTestLink {
		t.Errorf("the test: %+v", n)
	}

	// Both get another address.
	p.address.Store(new("address 2"))
	p.n.push.change(func(w *pushWant) { w.token++ })
	within(t, "both have it", func() bool {
		for _, hub := range []*server.Server{a, b} {
			if phones, err := hub.Store().PushPhones(t.Context()); err != nil || len(phones) != 1 || phones[0].Token != "address 2" {
				return false
			}
		}
		return true
	})

	p.ui.run(func() { p.n.set(false) })
	within(t, "neither knows it", func() bool { return len(phonesOf(t, a))+len(phonesOf(t, b)) == 0 })
}

// The permission is asked for in one place only, which the user's answer ends.
func TestPushAsksForNoPermission(t *testing.T) {
	hub, google := startPushHub(t)
	if err := dialDaemon(t, hub, hostOf(hub)).Call(t.Context(), protocol.MethodPushSetKeys, google.Keys(), nil); err != nil {
		t.Fatal(err)
	}
	p := newPushedPhone(t, map[string]*server.Server{hostOf(hub): hub}, hostOf(hub))
	within(t, "the hub knows the phone", func() bool { return p.n.push.covers(hostOf(hub)) })
	was := p.registered.Load()
	p.allowed.Store(false)                           // in the system's settings
	p.n.push.change(func(w *pushWant) { w.token++ }) // before the app has seen it
	within(t, "the app looked", func() bool { return !p.n.push.covers(hostOf(hub)) })
	p.ui.run(p.n.resume)
	p.ui.eventually(t, "the switch is off", func() bool { return !p.n.allows })
	time.Sleep(200 * time.Millisecond)
	if n := p.registered.Load(); n != was {
		t.Errorf("asked %d times more", n-was)
	}
}

// fakePushHub answers as a hub that knows the phone once it has registered.
type fakePushHub struct {
	project  string
	away     bool
	address  string
	register int
	during   func() // runs while the phone registers
}

func (h *fakePushHub) call(_ context.Context, method string, params, result any) error {
	if h.away {
		return errors.New("no answer")
	}
	if method == protocol.MethodPushRegister {
		h.register++
		if h.during != nil {
			h.during()
		}
		h.address = params.(protocol.PushRegisterParams).Token
	}
	status := result.(*protocol.PushStatus)
	if h.project != "" {
		status.Firebase = &protocol.PushFirebase{ProjectID: h.project}
	}
	if h.address != "" {
		status.Phones = []protocol.PushPhone{{ID: "phone-1"}}
	}
	return nil
}

func newTestPush(hubs map[string]*fakePushHub, address *string) *phonePush {
	p := newPhonePush("phone-1", nil)
	p.configure = func(context.Context, protocol.PushFirebase) error { return nil }
	p.register = func(context.Context) (string, error) { return *address, nil }
	p.allowed = func() bool { return true }
	p.dial = func(hub string) (pushCall, func(), error) { return hubs[hub].call, func() {}, nil }
	p.told = func(pushWant, protocol.PushStatus) {}
	p.changed = func() {}
	p.problem = func(string) {}
	p.saveHubs = func(map[string]pushHub) {}
	return p
}

// step does what run does for one change.
func (p *phonePush) step(t *testing.T, fn func(w *pushWant)) {
	t.Helper()
	p.change(fn)
	<-p.wake
	p.settle(t.Context(), p.want)
	if p.want.on {
		p.renew(t.Context(), p.want)
	}
}

func TestPushFollowsTheHubsProject(t *testing.T) {
	address := "one"
	hub := &fakePushHub{project: "p"}
	p := newTestPush(map[string]*fakePushHub{"a": hub}, &address)
	p.step(t, func(w *pushWant) { *w = pushWant{link: &pushLink{"a", hub.call}, on: true, may: true, front: true} })
	if !p.covers("a") {
		t.Fatal("the hub doesn't send")
	}
	hub.project = "another"
	p.step(t, func(w *pushWant) { w.link = &pushLink{"a", hub.call} })
	if p.covers("a") {
		t.Error("the app relies on an address of the project before, on a new link")
	}
	hub.project = "p"
	hub.during = func() { hub.project = "another" }
	p.step(t, func(w *pushWant) { w.token++ })
	if hub.register != 2 || p.covers("a") {
		t.Errorf("after %d registrations, the last while the project changed, the app relies on the hub: %v", hub.register, p.covers("a"))
	}
	var why string
	p.problem = func(s string) { why = s }
	p.step(t, func(w *pushWant) { w.front = false })
	if p.covers("a") || !strings.Contains(why, "started again") {
		t.Errorf("the app relies on an address of the project before; it says %q", why)
	}
}

// What the hub knew of the last time that the app was away says nothing of this
// time.
func TestEachTimeAwayCountsAnew(t *testing.T) {
	address := "one"
	hub := &fakePushHub{project: "p"}
	p := newTestPush(map[string]*fakePushHub{"a": hub}, &address)
	p.overlap = 0
	p.step(t, func(w *pushWant) { *w = pushWant{link: &pushLink{"a", hub.call}, on: true, may: true, front: true} })
	p.step(t, func(w *pushWant) { w.front = false })
	if !p.sends("a") {
		t.Fatal("the hub doesn't send")
	}
	p.change(func(w *pushWant) { w.front = true })
	p.change(func(w *pushWant) { w.front = false })
	if p.sends("a") {
		t.Error("the app relies on the hub before it knows")
	}
	p.step(t, func(*pushWant) {})
	if !p.sends("a") {
		t.Error("the hub doesn't send again")
	}
}

func TestPushTriesAgain(t *testing.T) {
	address := "one"
	hub := &fakePushHub{project: "p", away: true}
	p := newTestPush(map[string]*fakePushHub{"a": hub}, &address)
	p.pause = time.Millisecond
	p.step(t, func(w *pushWant) { *w = pushWant{link: &pushLink{"a", hub.call}, on: true, may: true, front: true} })
	select {
	case <-p.wake:
	case <-time.After(10 * time.Second):
		t.Error("the app doesn't call the hub again after an error")
	}
}

func TestSwitchOffStopsARegistration(t *testing.T) {
	address := "one"
	hub := &fakePushHub{project: "p"}
	p := newTestPush(map[string]*fakePushHub{"a": hub}, &address)
	p.saveHubs = func(map[string]pushHub) { p.change(func(w *pushWant) { w.on = false }) }
	p.step(t, func(w *pushWant) { *w = pushWant{link: &pushLink{"a", hub.call}, on: true, may: true, front: true} })
	if hub.register != 0 {
		t.Error("the phone is registered after the user turned notifications off")
	}
}

// Each hub gets the phone's new address once it can be reached, whichever is in
// use.
func TestEachHubGetsTheNewAddress(t *testing.T) {
	address := "one"
	a, b, none := &fakePushHub{project: "p"}, &fakePushHub{project: "p"}, &fakePushHub{}
	p := newTestPush(map[string]*fakePushHub{"a": a, "b": b, "none": none}, &address)
	use := func(id string, hub *fakePushHub) {
		p.step(t, func(w *pushWant) {
			*w = pushWant{link: &pushLink{id, hub.call}, on: true, may: true, front: true, token: w.token}
		})
	}
	use("a", a)
	use("b", b)
	use("none", none)
	a.away = true
	address = "two"
	p.step(t, func(w *pushWant) { w.token++ })
	if a.address != "one" || b.address != "two" {
		t.Fatalf("the hubs have %q and %q", a.address, b.address)
	}
	a.away = false
	was := b.register
	p.step(t, func(w *pushWant) { w.front = false })
	if a.address != "two" || b.register != was {
		t.Errorf("once it is back, the hub has %q; the other was told %d times more", a.address, b.register-was)
	}
}
