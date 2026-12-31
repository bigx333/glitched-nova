//go:build !android && !ios

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/push/fakegoogle"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/notice"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/mobile"
	"glitched-nova/internal/ui/state"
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
	hubs       atomic.Pointer[map[string]pushHub]
	address    atomic.Pointer[string]
	saved      map[string]pushedQuestion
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
		savePushed:  func(pushed map[string]pushedQuestion) { p.saved = pushed },
		save:        func(bool) {},
		keepRunning: func(string) func() { p.held.Add(1); return func() { p.held.Add(-1) } },
		dispatch:    p.ui.run,
	}
	p.address.Store(new("address"))
	push := newPhonePush("phone-1", nil)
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

// google brings what the hub sent. In front the app gets it, and otherwise the
// system shows it.
func (p *pushedPhone) google(t *testing.T, g *fakegoogle.Server, when string) pushedMessage {
	t.Helper()
	var sent []string
	within(t, when, func() bool { sent = append(sent, g.Take()...); return len(sent) > 0 })
	var m struct {
		Message struct {
			Notification, Data pushedMessage
		}
	}
	if err := json.Unmarshal([]byte(sent[0]), &m); err != nil || len(sent) != 1 {
		t.Fatalf("%s: sent %q, %v", when, sent, err)
	}
	return pushedMessage{Link: m.Message.Data.Link, Title: m.Message.Notification.Title, Body: m.Message.Notification.Body}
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
	link := notice.ThreadLink(th.ID, id)
	question := notice.PushLink(th.ID, id, true)
	suspend := func() { p.ui.run(p.n.suspend) }
	resume := func() { p.ui.run(p.n.resume) }
	answer := func(r protocol.RuntimeRequest) {
		t.Helper()
		if err := hub.Store().DismissRuntimeRequest(ctx, r.ID); err != nil {
			t.Fatal(err)
		}
		p.backend.askFor(protocol.HintEvent{Table: protocol.TableRuntimeRequests, Op: protocol.HintUpdate})
	}
	sends := func(want bool) {
		t.Helper()
		within(t, fmt.Sprint("the hub sends: ", want), func() bool { return p.n.push.sends(id) == want })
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
	if p.n.push.sends(id) || len(phonesOf(t, hub)) != 0 {
		t.Error("a phone without Google's services")
	}
	p.noGoogle.Store(false)
	resume()
	sends(true)
	if !slices.Equal(phonesOf(t, hub), []string{"phone-1"}) {
		t.Fatalf("the hub has the phones %q", phonesOf(t, hub))
	}
	p.ui.eventually(t, "that is over", func() bool { return p.st.PhonePushProblem == "" })
	// The app's own from before goes as it did.
	answer(oldest)
	if n := p.note(t, "after the first answer"); n != (phoneNote{id: link}) {
		t.Errorf("after the first answer: %+v", n)
	}

	// From here on only the hub's are shown. In front, the system leaves that to
	// the app.
	first := ask()
	m := p.google(t, google, "in front")
	p.quiet(t, "before the hub's comes")
	p.n.arrived(m)
	if n := p.note(t, "in front"); n != (phoneNote{id: question, title: "Nova needs your input", body: "Deploy"}) {
		t.Errorf("in front: %+v", n)
	}
	p.ui.run(func() {
		works()
		p.n.suspend()
	})
	if p.held.Load() != 0 {
		t.Error("the app stays in the background, although the hub sends")
	}
	second := ask()
	if m := p.google(t, google, "in the background"); m.Link != question {
		t.Errorf("in the background: %+v", m)
	}
	p.quiet(t, "while the hub sends")

	// One that comes too late goes again, as the hub's list has no such question.
	other, err := app.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Other", WorktreeMode: "scratch", ProviderID: "mock", ModelID: "mock-sonnet"})
	if err != nil {
		t.Fatal(err)
	}
	late := pushedMessage{Link: notice.PushLink(other.ID, id, true), Title: "Nova needs your input"}
	p.n.arrived(late)
	if n := p.note(t, "a late one"); n.id != late.Link || n.title != late.Title {
		t.Errorf("a late one: %+v", n)
	}
	if n := p.note(t, "a late one again"); n != (phoneNote{id: late.Link}) {
		t.Errorf("a late one stays: %+v", n)
	}

	// The question's goes once nothing waits any more, and that of a run stays.
	answer(first)
	p.quiet(t, "while the thread asks something else")
	answer(second)
	if n := p.note(t, "after the answer"); n != (phoneNote{id: question}) {
		t.Errorf("after the answer: %+v", n)
	}

	// So too if the app was ended meanwhile, and doesn't know what the hub sent.
	p.ui.run(func() { clear(p.n.pushed) })
	resume()
	if n := p.note(t, "back again"); n != (phoneNote{id: question}) {
		t.Errorf("back again: %+v", n)
	}

	// While Google refuses, the app shows them itself. The hub's test is a success.
	google.Refuse(400, "", "")
	refused := ask()
	within(t, "the hub notes the refusal", func() bool {
		phones, err := hub.Store().PushPhones(ctx)
		return err == nil && len(phones) == 1 && phones[0].Problem != ""
	})
	resume()
	sends(false)
	own := ask()
	if n := p.note(t, "while Google refuses"); n.id != link {
		t.Errorf("while Google refuses: %+v", n)
	}
	within(t, "the hub is done with it", func() bool {
		rows, err := hub.Store().ReadQuery(ctx, `SELECT 1 FROM push_outbox WHERE request_id = ? AND done_at IS NOT NULL`, own.ID)
		return err == nil && len(rows.Values) == 1
	})
	google.Refuse(0, "", "")
	if err := app.Call(ctx, protocol.MethodPushTest, protocol.PushPhoneParams{PhoneID: "phone-1"}, nil); err != nil {
		t.Fatal(err)
	}
	resume()
	sends(true)

	// The key goes, so all is as before. The hub says once more what it has sent.
	p.ui.run(func() { clear(p.n.pushed) })
	if err := app.Call(ctx, protocol.MethodPushRemoveKeys, nil, nil); err != nil {
		t.Fatal(err)
	}
	resume()
	sends(false)
	p.ui.eventually(t, "the app knows what the hub has sent", func() bool { return p.n.pushed[question].Thread == th.ID })
	if n := len(phonesOf(t, hub)); n != 0 {
		t.Errorf("the hub still has %d phones, and would send with a new key", n)
	}
	// The app starts again, and only then are the questions answered.
	p.ui.run(func() {
		p.n.pushed = p.saved
		p.n.start(true, true)
	})
	answer(refused)
	answer(own)
	gone := []string{p.note(t, "one is gone").id, p.note(t, "both are gone").id}
	if slices.Sort(gone); !slices.Equal(gone, []string{link, question}) {
		t.Errorf("after all answers %q are gone", gone)
	}
	p.ui.eventually(t, "nothing is saved any more", func() bool { return len(p.saved) == 0 })
	if err := app.Call(ctx, protocol.MethodPushSetKeys, google.Keys(), nil); err != nil {
		t.Fatal(err)
	}
	resume()
	sends(true)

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
	within(t, "both know it", func() bool { return p.n.push.sends(hostOf(b)) && len(phonesOf(t, a)) == 1 })

	// What the other hub sends while the app is in front, only the app can show.
	// It shows none about the thread or the question on screen.
	p.ui.run(func() {
		p.n.sh.ActiveThreadID = "t"
		ui.NewTester(func() { p.st.ShowCards(func() string { return "t2/1" }) }, 100, 100)
	})
	p.n.arrived(pushedMessage{Link: notice.PushLink("t2", hostOf(b), true), Title: "Nova needs your input"})
	p.n.arrived(pushedMessage{Link: notice.PushLink("t", hostOf(b), false), Title: "Turn completed"})
	p.n.arrived(pushedMessage{Link: notice.PushLink("t", hostOf(a), false), Title: "Run failed"})
	p.n.arrived(pushedMessage{Title: "Notifications from your hub work"})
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

// While the app isn't connected it doesn't ask the hub, and it does once it is.
func TestPushFollowsTheConnection(t *testing.T) {
	hub, google := startPushHub(t)
	if err := dialDaemon(t, hub, hostOf(hub)).Call(t.Context(), protocol.MethodPushSetKeys, google.Keys(), nil); err != nil {
		t.Fatal(err)
	}
	proxy := newDroppableProxy(t, hostOf(hub))
	id := proxy.ln.Addr().String()
	var logged logText
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	p := newPushedPhone(t, map[string]*server.Server{id: hub}, id)
	within(t, "the hub sends", func() bool { return p.n.push.sends(id) })

	proxy.down.Store(true)
	proxy.drop()
	within(t, "the connection is lost", func() bool {
		p.n.push.mu.Lock()
		defer p.n.push.mu.Unlock()
		return p.n.push.want.link.downTo(id)
	})
	p.address.Store(new("address 2"))
	p.n.push.change(func(w *pushWant) { w.token++ })
	p.ui.run(p.n.resume)
	time.Sleep(300 * time.Millisecond) // It would ask again every 50.
	if text := logged.String(); strings.Contains(text, "the hub's notifications") || strings.Contains(text, "an old address") {
		t.Errorf("without a connection the app asks: %s", text)
	}
	if !p.n.push.sends(id) {
		t.Error("the hub may still send, but the app shows them too")
	}
	proxy.down.Store(false)
	if err := p.becomeActive(t); err != nil {
		t.Fatal(err)
	}
	within(t, "the hub has the new address", func() bool {
		phones, err := hub.Store().PushPhones(t.Context())
		return err == nil && len(phones) == 1 && phones[0].Token == "address 2"
	})
}

// Nor does it reach the hub in use by another way while it can't connect to it,
// and a call that comes just as the connection is lost isn't repeated by itself.
func TestPushWaitsForTheHubInUse(t *testing.T) {
	hub := startMockDaemon(t)
	proxy := newDroppableProxy(t, hostOf(hub))
	proxy.down.Store(true)
	id := proxy.ln.Addr().String()
	app := newPhoneApp(t, func(*http.Request) {}, map[string]*server.Server{id: hub}, id)
	push := newPhonePush("phone-1", nil)
	push.serve(&phoneNotifier{}, app.MobileHubManager, app.backend)
	if !push.want.link.downTo(id) {
		t.Errorf("before the start the link is %+v", push.want.link)
	}
	app.push = push
	if err := app.start(t); err == nil {
		t.Fatal("connected to a hub that is down")
	}
	if link := app.push.want.link; !link.downTo(id) {
		t.Errorf("after a failed start the link is %+v", link)
	}
	// So from the start of an attempt on, as this one ends before it connects.
	if _, err := app.store.Save(client.HubProfile{ID: "no token", Kind: client.HubKindRemote, Address: "http://127.0.0.1:1"}, ""); err != nil {
		t.Fatal(err)
	}
	if err := app.SwitchHub(t.Context(), "no token"); err == nil || !app.push.want.link.downTo("no token") {
		t.Errorf("without a token: %v, and the link is %+v", err, app.push.want.link)
	}

	p := newTestPush(nil, new("one"))
	p.pause = time.Millisecond
	p.dial = func(hub string) (pushCall, func(), error) {
		t.Errorf("the app calls %q by another way", hub)
		return nil, nil, errors.New("no")
	}
	p.hubs["a"] = pushHub{Project: "p", Address: "?", Sends: true}
	p.firebase = &protocol.PushFirebase{ProjectID: "p"}
	p.step(t, func(w *pushWant) { *w = pushWant{link: &pushLink{hub: "a"}, on: true, may: true, token: 1} })
	p.step(t, func(w *pushWant) { w.on = false })
	// The user changes to another hub while the phone gets its address.
	p.hubs = map[string]pushHub{"c": {Project: "p", Address: "?", Sends: true}}
	register := p.register
	p.register = func(ctx context.Context) (string, error) {
		p.change(func(w *pushWant) { w.link = &pushLink{hub: "c"} })
		return register(ctx)
	}
	p.step(t, func(w *pushWant) { *w = pushWant{link: &pushLink{hub: "a"}, on: true, may: true, token: 2} })
	p.register = register
	select {
	case <-p.wake:
	default:
		t.Fatal("the phone didn't ask for its address")
	}
	calls := 0
	p.hubs = map[string]pushHub{"b": {Project: "p", Address: "?", Sends: true}} // with an old address
	lost := func(context.Context, string, any, any) error { calls++; return client.ErrNotConnected }
	p.step(t, func(w *pushWant) { *w = pushWant{link: &pushLink{"b", lost}, on: true, may: true, token: 2} })
	select {
	case <-p.wake:
		t.Error("it asks again before the next connection")
	case <-time.After(100 * time.Millisecond):
	}
	if calls != 1 {
		t.Errorf("%d calls", calls)
	}
}

// downTo reports whether hub is the one in use and the app isn't connected to it.
func (l *pushLink) downTo(hub string) bool { return l != nil && l.hub == hub && !l.up() }

type logText struct {
	mu sync.Mutex
	strings.Builder
}

func (l *logText) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.Builder.Write(b)
}

func (l *logText) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.Builder.String()
}

// The permission is asked for in one place only, which the user's answer ends.
func TestPushAsksForNoPermission(t *testing.T) {
	hub, google := startPushHub(t)
	if err := dialDaemon(t, hub, hostOf(hub)).Call(t.Context(), protocol.MethodPushSetKeys, google.Keys(), nil); err != nil {
		t.Fatal(err)
	}
	p := newPushedPhone(t, map[string]*server.Server{hostOf(hub): hub}, hostOf(hub))
	within(t, "the hub knows the phone", func() bool { return p.n.push.sends(hostOf(hub)) })
	was := p.registered.Load()
	p.allowed.Store(false)                           // in the system's settings
	p.n.push.change(func(w *pushWant) { w.token++ }) // before the app has seen it
	p.ui.run(p.n.resume)
	p.ui.eventually(t, "the switch is off", func() bool { return !p.n.allows })
	time.Sleep(200 * time.Millisecond)
	if n := p.registered.Load(); n != was {
		t.Errorf("asked %d times more", n-was)
	}
}

// fakePushHub answers as a hub that keeps the phone's address.
type fakePushHub struct {
	project  string
	apple    *protocol.PushApple
	system   string // the phone's
	away     bool
	address  string
	register int
	during   func() // runs while the phone registers
}

func (h *fakePushHub) call(_ context.Context, method string, params, result any) error {
	if h.away {
		return errors.New("no answer")
	}
	switch method {
	case protocol.MethodPushUnregister:
		h.address = ""
		return nil
	case protocol.MethodPushRegister:
		h.register++
		p := params.(protocol.PushRegisterParams)
		h.address, h.system = p.Token, p.System
		if h.during != nil {
			h.during()
		}
	}
	status := result.(*protocol.PushStatus)
	if h.project != "" {
		status.Firebase = &protocol.PushFirebase{ProjectID: h.project}
	}
	status.Apple = h.apple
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
	p.asked = func(string, []string) <-chan struct{} {
		saved := make(chan struct{})
		close(saved)
		return saved
	}
	p.problem = func(string) {}
	p.saveHubs = func(map[string]pushHub) {}
	return p
}

// step does what run does for one change.
func (p *phonePush) step(t *testing.T, fn func(w *pushWant)) {
	t.Helper()
	p.change(fn)
	<-p.wake
	p.settle(t.Context())
}

// Only the hub's answer changes who shows the notifications.
func TestTheHubSaysWhetherItSends(t *testing.T) {
	address := "one"
	hub := &fakePushHub{project: "p", away: true}
	p := newTestPush(map[string]*fakePushHub{"a": hub}, &address)
	p.pause = time.Millisecond
	p.step(t, func(w *pushWant) { *w = pushWant{link: &pushLink{"a", hub.call}, on: true, may: true} })
	if p.sends("a") {
		t.Error("before it has answered")
	}
	hub.away = false
	select {
	case <-p.wake:
	case <-time.After(10 * time.Second):
		t.Fatal("the app doesn't call the hub again after an error")
	}
	if p.settle(t.Context()); !p.sends("a") {
		t.Error("registered, but the app shows them")
	}
	visit := func(w *pushWant) { w.visit++ }
	p.pause = time.Hour
	hub.away = true
	if p.step(t, visit); !p.sends("a") {
		t.Error("the hub doesn't answer, so it may still send, but the app shows them too")
	}
	p.step(t, func(w *pushWant) {
		w.link = &pushLink{"a", func(context.Context, string, any, any) error { return client.ErrClientClosed }}
	})
	if !p.sends("a") {
		t.Error("the link was closed, so the hub may still send, but the app shows them too")
	}
	p.step(t, func(w *pushWant) { w.link = &pushLink{"a", hub.call} })
	hub.away = false

	// The project changes while the phone registers, and then for good.
	hub.during = func() { hub.project = "another" }
	if p.step(t, visit); p.sends("a") || hub.address != "" {
		t.Errorf("an address of the project before: the app relies on it, or the hub has %q", hub.address)
	}
	hub.during, hub.address = nil, "one"
	p.hubs["a"] = pushHub{Project: "p", Address: "?", Sends: true}
	var why string
	p.problem = func(s string) { why = s }
	if p.step(t, visit); p.sends("a") || hub.address != "" || !strings.Contains(why, "started again") {
		t.Errorf("another project: the hub has %q, and the app says %q", hub.address, why)
	}
}

// Once the phone has left, the hub no longer knows what it sent.
func TestTheAppSavesTheQuestionsBeforeItLeaves(t *testing.T) {
	address := "one"
	hub := &fakePushHub{project: "p"}
	p := newTestPush(map[string]*fakePushHub{"a": hub}, &address)
	p.step(t, func(w *pushWant) { *w = pushWant{link: &pushLink{"a", hub.call}, on: true, may: true} })
	saving, saved := make(chan struct{}), make(chan struct{})
	p.asked = func(string, []string) <-chan struct{} { close(saving); return saved }
	left := make(chan error)
	go func() { left <- p.leave(t.Context(), "a", hub.call) }()
	<-saving
	select {
	case <-left:
		t.Error("the app has left before it saved them")
		return
	case <-time.After(100 * time.Millisecond):
	}
	close(saved)
	if err := <-left; err != nil || hub.address != "" {
		t.Errorf("the hub still has %q, %v", hub.address, err)
	}
}

func TestSwitchOffStopsARegistration(t *testing.T) {
	address := "one"
	hub := &fakePushHub{project: "p"}
	p := newTestPush(map[string]*fakePushHub{"a": hub}, &address)
	p.saveHubs = func(map[string]pushHub) { p.change(func(w *pushWant) { w.on = false }) }
	p.step(t, func(w *pushWant) { *w = pushWant{link: &pushLink{"a", hub.call}, on: true, may: true} })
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
		p.step(t, func(w *pushWant) { *w = pushWant{link: &pushLink{id, hub.call}, on: true, may: true, token: w.token} })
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
	p.step(t, func(w *pushWant) { w.visit++ })
	if a.address != "two" || b.register != was {
		t.Errorf("once it is back, the hub has %q; the other was told %d times more", a.address, b.register-was)
	}
}

// An iPhone has the same address for each hub that can send through Apple.
func TestAnIPhoneNeedsAppleKeys(t *testing.T) {
	address := "one"
	a, b := &fakePushHub{apple: &protocol.PushApple{KeyID: "A"}}, &fakePushHub{apple: &protocol.PushApple{KeyID: "B"}, project: "p"}
	google, broken := &fakePushHub{project: "p"}, &fakePushHub{apple: &protocol.PushApple{KeyID: "A", Problem: "broken"}}
	p := newTestPush(map[string]*fakePushHub{"a": a, "b": b, "google": google, "broken": broken}, &address)
	p.system = protocol.PushSystemIOS
	p.problem = func(why string) {
		if why != "" {
			t.Errorf("the app says %q", why)
		}
	}
	use := func(id string, hub *fakePushHub) {
		p.step(t, func(w *pushWant) {
			*w = pushWant{link: &pushLink{id, hub.call}, on: true, may: true, token: w.token, visit: w.visit + 1}
		})
	}
	use("google", google)
	use("broken", broken)
	if p.address != "" || google.register+broken.register != 0 || p.sends("google") || p.sends("broken") {
		t.Error("the phone takes part without a key that the hub can use")
	}
	use("a", a)
	use("b", b)
	for id, hub := range map[string]*fakePushHub{"a": a, "b": b} {
		if !p.sends(id) || hub.address != "one" || hub.system != protocol.PushSystemIOS {
			t.Errorf("%s: sends %v, to %q of %q", id, p.sends(id), hub.address, hub.system)
		}
	}
	address = "two"
	p.step(t, func(w *pushWant) { w.token++ })
	if a.address != "two" || b.address != "two" {
		t.Errorf("the hubs have %q and %q", a.address, b.address)
	}
	b.apple = nil
	if use("b", b); p.sends("b") || b.address != "" || !p.sends("a") {
		t.Errorf("after the key is gone the hub has %q", b.address)
	}
	p.register = func(context.Context) (string, error) { return "", context.DeadlineExceeded }
	var why string
	p.problem = func(s string) { why = s }
	if use("a", a); !strings.Contains(why, "no address in time") {
		t.Errorf("without an answer of Apple: %q", why)
	}
}

// An iPhone shows a hub's notification by itself, and asks the app only whether
// to do that in front.
func TestAnIPhoneAsksWhatToShow(t *testing.T) {
	st := state.NewAppState(nil)
	st.ActiveHub.ID = "h"
	var removed []string
	p := newTestPush(nil, new(""))
	p.system = protocol.PushSystemIOS
	asked := make(chan string, 8)
	p.asked = func(hub string, threads []string) <-chan struct{} { asked <- hub + " " + threads[0]; return nil }
	n := &phoneNotifier{st: st, sh: mobile.NewShell(), push: p, want: true, allows: true, dispatch: func(fn func()) { fn() },
		show:       func(id, _, _, _ string) error { t.Errorf("the app shows %q itself", id); return nil },
		remove:     func(id string) { removed = append(removed, id) },
		savePushed: func(map[string]pushedQuestion) {}}
	n.sh.ActiveThreadID = "t"
	ui.NewTester(func() { st.ShowCards(func() string { return "t2/1" }) }, 100, 100)
	for _, c := range []struct {
		what, link  string
		shows, asks bool
	}{
		{"the app's own, or a test", "", true, false},
		{"about the thread on screen", notice.PushLink("t", "h", false), false, false},
		{"about the question on screen", notice.PushLink("t2", "h", true), false, false},
		{"about another thread", notice.PushLink("t2", "h", false), true, false},
		{"another question", notice.PushLink("t", "h", true), true, true},
		{"another hub", notice.PushLink("t", "h2", false), true, false},
		{"no link", "%", false, false},
	} {
		// The hub's list is asked for only once the phone has shown it. A removal
		// before that would find nothing.
		start := time.Now()
		if got := n.present(pushedMessage{Link: c.link}, 50*time.Millisecond); got != c.shows {
			t.Errorf("%s: shows %v", c.what, got)
		}
		wait := 100 * time.Millisecond
		if c.asks {
			wait = 10 * time.Second
		}
		select {
		case <-asked:
			if !c.asks || time.Since(start) < 50*time.Millisecond {
				t.Errorf("%s: noted as a question after %v", c.what, time.Since(start))
			}
		case <-time.After(wait):
			if c.asks {
				t.Errorf("%s: not noted as a question", c.what)
			}
		}
	}
	n.hidden = true
	if !n.presents(pushedMessage{Link: notice.PushLink("t", "h", false)}) {
		t.Error("the app isn't on screen, but it keeps one back")
	}
	n.want = false
	if n.presents(pushedMessage{Link: notice.PushLink("t9", "h", false)}) {
		t.Error("shown although the user turned them off")
	}
	n.arrived(pushedMessage{Title: "a test, on Android"}) // show tells if it is shown
	if n.posted != nil {
		<-n.posted
	}
	n.want, n.hidden, n.sh.ActiveThreadID, st.ActiveHub.ID = true, false, "", ""
	if !n.presents(pushedMessage{}) {
		t.Error("a test isn't shown while no hub is in use")
	}
	st.ActiveHub.ID = "h"

	n.expect("h", false, "t")
	n.forgetPushed(func(string) bool { return true })
	<-n.posted
	if want := []string{notice.AppleID(notice.PushLink("t", "h", true))}; !slices.Equal(removed, want) {
		t.Errorf("removed %q, want %q", removed, want)
	}
}

// On Android the app shows a question before it asks whether that has an answer.
func TestAndroidShowsBeforeItChecks(t *testing.T) {
	st := state.NewAppState(nil)
	st.ActiveHub.ID = "h"
	var did []string
	p := newTestPush(nil, new(""))
	p.asked = func(string, []string) <-chan struct{} { did = append(did, "check"); return nil }
	n := &phoneNotifier{st: st, sh: mobile.NewShell(), push: p, want: true, allows: true, dispatch: func(fn func()) { fn() },
		show: func(string, string, string, string) error { did = append(did, "show"); return nil }}
	n.arrived(pushedMessage{Link: notice.PushLink("t", "h", true), Title: "Nova needs your input"})
	<-n.posted
	if !slices.Equal(did, []string{"show", "check"}) {
		t.Errorf("the app did %q", did)
	}
}

// A question of a closed app's time goes only once the app has the hub's list.
func TestPushedQuestionsWaitForTheList(t *testing.T) {
	st := state.NewAppState(nil)
	st.ActiveHub.ID = "h"
	var removed []string
	n := &phoneNotifier{st: st, remove: func(id string) { removed = append(removed, id) }, dispatch: func(fn func()) { fn() },
		savePushed: func(map[string]pushedQuestion) {}}
	pass := func(listed bool) int {
		n.forgetPushed(func(string) bool { return listed })
		if n.posted != nil {
			<-n.posted
		}
		return len(removed)
	}
	set := func(status protocol.RuntimeRequestStatus) {
		st.ActiveRequests["t"] = []protocol.RuntimeRequest{{ID: "1", ThreadID: "t", Status: status}}
	}
	set(protocol.RequestStatusResolved)
	n.expect("h", true, "t")
	n.expect("h", false, "t")
	n.expect("another", false, "t")
	if pass(false) != 0 {
		t.Error("removed, although the hub may have asked again")
	}
	set(protocol.RequestStatusPending)
	if pass(true) != 0 {
		t.Error("removed while it waits")
	}
	set(protocol.RequestStatusResolved)
	if pass(false) != 1 || removed[0] != notice.PushLink("t", "h", true) {
		t.Errorf("after the answer: removed %q", removed)
	}
}
