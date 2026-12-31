package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/accountpool"
	"glitched-nova/internal/daemon/orchestrator"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/push/fakegoogle"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/portcarry"
	"glitched-nova/internal/protocol"
)

func TestTheHubPushesToPhones(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	google := fakegoogle.New(t)
	dir := t.TempDir()
	hub, err := server.New(server.Config{DataDir: dir, ListenAddr: "127.0.0.1:0", PushGoogle: google.URL, Registry: provider.NewRegistry(provider.NewMockAdapter())})
	if err != nil {
		t.Fatal(err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
	app := newConnectedClient(t, hub, hub.Tokens().Full, protocol.ScopeFull)
	machine := startTestServer(t)
	host, err := app.HostAdd(ctx, protocol.HostAddParams{Name: "workshop", Transport: protocol.HostTransportDirect, HTTPURL: machine.URL(), WSURL: machine.WSURL(), Token: machine.Tokens().Full})
	if err != nil {
		t.Fatal(err)
	}
	paired, err := hub.Store().CreateRemoteToken(ctx, "Pixel", "phone-login", protocol.ScopeFull)
	if err != nil {
		t.Fatal(err)
	}
	phone := newConnectedClient(t, hub, "phone-login", protocol.ScopeFull)

	call := func(method string, p any) (s protocol.PushStatus) {
		t.Helper()
		if err := phone.Call(ctx, method, p, &s); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
		return s
	}
	agent := newConnectedClient(t, hub, hub.Tokens().Agent, protocol.ScopeAgent)
	for _, m := range []string{protocol.MethodPushStatus, protocol.MethodPushSetKeys, protocol.MethodPushSetAppleKey, protocol.MethodPushRegister} {
		if err := agent.Call(ctx, m, google.Keys(), nil); err == nil {
			t.Errorf("an agent can call %s", m)
		}
	}
	call(protocol.MethodPushSetKeys, google.Keys())
	me := protocol.PushRegisterParams{PhoneID: "pixel", Name: "Pixel", System: "android", Token: "address", HubRef: "h"}
	if s := call(protocol.MethodPushRegister, me); len(s.Phones) != 1 || s.Phones[0].Name != "Pixel" || s.Firebase == nil {
		t.Fatalf("%+v", s)
	}

	hide := func(titles string) {
		t.Helper()
		if _, err := hub.Store().UpdatePreferences(ctx, []byte(`{"pushHideThreadTitles":`+titles+`}`)); err != nil {
			t.Fatal(err)
		}
	}
	hide("true")

	// wants waits for one notification, about a thread.
	wants := func(when, threadID, title string) {
		t.Helper()
		var got []string
		eventually(t, 20*time.Second, func() bool { got = append(got, google.Take()...); return len(got) > 0 }, when)
		if len(got) != 1 || !strings.Contains(got[0], "nova://thread/"+threadID+"?hub=h") || !strings.Contains(got[0], title) || strings.Contains(got[0], "Secret") {
			t.Fatalf("%s: %q", when, got)
		}
	}
	hub.Engine().Hub().PublishDelta(protocol.DeltaEvent{Kind: protocol.DeltaRunEnd, ThreadID: "first", RunEnd: &protocol.RunEndDelta{RunID: "r", Status: protocol.RunStatusFailed}})
	wants("a run that fails right after", "first", "Failed")
	thread := func(hostID string, p protocol.ThreadCreateParams) *protocol.Thread {
		t.Helper()
		p.HostID, p.Title, p.WorktreeMode, p.ProviderID, p.ModelID = hostID, "Secret plan", "scratch", "mock", "mock-sonnet"
		th, err := app.ThreadCreate(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return th
	}
	ask := func(th *protocol.Thread) {
		t.Helper()
		if _, err := app.RequestCreate(ctx, protocol.RequestCreateParams{ThreadID: th.ID, Kind: protocol.RequestKindClarify, Title: "Secret?"}); err != nil {
			t.Fatal(err)
		}
	}
	send := func(th *protocol.Thread) {
		t.Helper()
		if _, err := app.MessageSend(ctx, protocol.MessageSendParams{ThreadID: th.ID, Text: "Secret work"}); err != nil {
			t.Fatal(err)
		}
	}
	here, there := thread("", protocol.ThreadCreateParams{}), thread(host.ID, protocol.ThreadCreateParams{})
	for _, th := range []*protocol.Thread{here, there} {
		send(th)
		wants("a run", th.ID, "Finished")
		ask(th)
		wants("a question", th.ID, "Needs your answer")
	}
	// Its parent hears of crew that finished, unless the user wrote to it. The
	// answer to a report isn't news in any thread.
	crew := thread("", protocol.ThreadCreateParams{ParentThreadID: here.ID, InitialPrompt: "Secret work"})
	done := func(id string, after time.Time) (at time.Time) {
		t.Helper()
		eventually(t, 20*time.Second, func() bool {
			th, err := app.ThreadGet(ctx, id)
			if err != nil || th.LastTurnEndedAt == nil || !th.LastTurnEndedAt.After(after) || th.AtWork() {
				return false
			}
			at = *th.LastTurnEndedAt
			return true
		}, "it works")
		return at
	}
	end := done(crew.ID, time.Time{})
	wants("crew that the user started", crew.ID, "Finished")
	send(crew)
	wants("crew that the user wrote to", crew.ID, "Finished")
	end = done(crew.ID, end)
	report := func(id string) {
		t.Helper()
		if _, err := hub.Engine().DeliverAgentNotification(ctx, orchestrator.AgentNotificationParams{TargetThreadID: id, FromTitle: "Crew", Summary: "Secret news"}); err != nil {
			t.Fatal(err)
		}
	}
	before, err := app.ThreadGet(ctx, here.ID)
	if err != nil {
		t.Fatal(err)
	}
	report(crew.ID)
	report(here.ID)
	done(crew.ID, end)
	done(here.ID, *before.LastTurnEndedAt)
	ask(crew)
	wants("crew that asks", crew.ID, "Needs your answer")

	hide("false")
	other := thread("", protocol.ThreadCreateParams{})
	ask(other)
	eventually(t, 20*time.Second, func() bool {
		got := google.Take()
		return len(got) == 1 && strings.Contains(got[0], `"notification":{"body":"Needs your answer","title":"Secret plan"}`)
	}, "the title")
	send(other) // Of its text, nothing goes out.
	eventually(t, 20*time.Second, func() bool {
		got := google.Take()
		return len(got) == 1 && strings.Contains(got[0], `"notification":{"body":"Finished","title":"Secret plan"}`)
	}, "the title of a run")
	hub.Engine().Hub().PublishDelta(protocol.DeltaEvent{Kind: protocol.DeltaRunEnd, ThreadID: other.ID, RunEnd: &protocol.RunEndDelta{RunID: "r2", Status: protocol.RunStatusFailed, Error: "Secret error", Answer: "Secret answer"}})
	eventually(t, 20*time.Second, func() bool {
		got := google.Take()
		return len(got) == 1 && strings.Contains(got[0], `"notification":{"body":"Failed","title":"Secret plan"}`) && !strings.Contains(got[0], "error") && !strings.Contains(got[0], "answer")
	}, "the title of a failure")

	hide("true")

	// The phone hears which threads have asked, to remove what has an answer.
	if got := call(protocol.MethodPushRegister, me).Asked; len(got) != 4 || !slices.Contains(got, other.ID) {
		t.Errorf("the phone hears of questions in %q", got)
	}
	_ = phone.Close()

	// The machine is away as it asks, and as that is answered.
	away := func(change func(context.Context) error) {
		t.Helper()
		if _, err := app.HostDisconnect(ctx, host.ID); err != nil {
			t.Fatal(err)
		}
		if err := change(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := app.HostConnect(ctx, host.ID); err != nil {
			t.Fatal(err)
		}
	}
	asks := protocol.RuntimeRequest{ThreadID: there.ID, Kind: protocol.RequestKindClarify, Title: "Secret?"}
	quiet := func(ctx context.Context) (err error) {
		asks.ID = ""
		asks, err = machine.Store().CreateRuntimeRequest(ctx, asks)
		return err
	}
	away(quiet)
	wants("a question while its machine was away", there.ID, "Needs your answer")
	google.Refuse(503, "2", "")
	away(quiet)
	eventually(t, 20*time.Second, func() bool {
		phones, err := hub.Store().PushPhones(ctx)
		return err == nil && phones[0].Problem != ""
	}, "it wasn't refused")
	away(func(ctx context.Context) error { return machine.Store().DismissRuntimeRequest(ctx, asks.ID) })
	google.Refuse(0, "", "")
	time.Sleep(11 * time.Second)
	if got := google.Take(); len(got) > 0 {
		t.Errorf("an answered question: %q", got)
	}

	// However a phone signs in, unpairing it ends its notifications.
	ticket := func() string {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, hub.URL()+"/api/ws-ticket", nil)
		req.Header.Set("Authorization", "Bearer phone-login")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		var out struct{ Ticket string }
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out.Ticket
	}
	for id, dial := range map[string]struct {
		query string
		opts  websocket.DialOptions
	}{
		"ticket":   {"?ticket=" + ticket(), websocket.DialOptions{}},
		"two":      {"", websocket.DialOptions{HTTPHeader: http.Header{"X-Nova-Token": {"wrong"}, "Authorization": {"Bearer phone-login"}}}},
		"protocol": {"", websocket.DialOptions{Subprotocols: []string{"nova-bearer.phone-login"}}},
	} {
		conn, _, err := websocket.Dial(ctx, hub.WSURL()+dial.query, &dial.opts)
		if err != nil {
			t.Fatal(id, err)
		}
		defer conn.CloseNow()
		if err := conn.Write(ctx, websocket.MessageText, []byte(`{"id":1,"method":"push.register","params":{"phoneId":"`+id+`","system":"android","token":"`+id+`"}}`)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := conn.Read(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if phones, err := hub.Store().PushPhones(ctx); err != nil || len(phones) != 4 {
		t.Fatalf("%+v, %v", phones, err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, "push-secrets.json"))
	if err != nil || !strings.Contains(string(raw), "PRIVATE KEY") {
		t.Fatalf("the key isn't where it belongs: %v", err)
	}
	// Port tunnels end with the sign-in as well, and so does the client that
	// asks for it, once it has the answer.
	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer echo.Close()
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); _, _ = io.Copy(c, c) }()
		}
	}()
	phone = newConnectedClient(t, hub, "phone-login", protocol.ScopeFull)
	tunnel, err := phone.DialPath(ctx, portcarry.Path("", echo.Addr().(*net.TCPAddr).Port))
	if err != nil {
		t.Fatal(err)
	}
	defer tunnel.CloseNow()
	// One whose server reads nothing, so that both ways are stuck.
	deaf, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer deaf.Close()
	stuck, err := phone.DialPath(ctx, portcarry.Path("", deaf.Addr().(*net.TCPAddr).Port))
	if err != nil {
		t.Fatal(err)
	}
	defer stuck.CloseNow()
	server, err := deaf.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	var wrote atomic.Int64
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for stuck.Write(ctx, websocket.MessageBinary, make([]byte, 32<<10)) == nil {
			wrote.Add(1)
		}
	}()
	for last := int64(-1); last != wrote.Load(); time.Sleep(time.Second) {
		last = wrote.Load()
	}
	select {
	case <-ended:
		t.Fatal("the tunnel ended before the sign-out")
	default:
	}
	relay, err := phone.DialPathWith(ctx, accountpool.RelayPath, accountpool.RelayHub{Process: "phone"}.Header())
	if err != nil {
		t.Fatal(err)
	}
	defer relay.CloseNow()
	if _, err := hub.Store().CreateRemoteToken(ctx, "Fold", "other-login", protocol.ScopeFull); err != nil {
		t.Fatal(err)
	}
	fold := newConnectedClient(t, hub, "other-login", protocol.ScopeFull)
	unused := ticket()
	call(protocol.MethodPushTest, protocol.PushPhoneParams{PhoneID: "pixel"})
	if got := google.Take(); len(got) != 1 || !strings.Contains(got[0], "Notifications from your hub work") {
		t.Errorf("the test: %q", got)
	}
	// The user agreed to something else: a phone without a sign-in of its own.
	if err := app.Call(ctx, protocol.MethodPushSignOut, protocol.PushSignOutParams{PhoneID: "pixel"}, nil); err == nil || !strings.Contains(err.Error(), "signed in again") {
		t.Errorf("a phone that signed in another way: %v", err)
	}
	if holds, err := hub.Store().RemoteTokenHolds(ctx, paired.ID); err != nil || !holds {
		t.Errorf("the token holds: %v, %v", holds, err)
	}
	if s := call(protocol.MethodPushSignOut, protocol.PushSignOutParams{PhoneID: "pixel", SignInID: paired.ID}); len(s.Phones) != 0 {
		t.Errorf("after the sign-out: %+v", s)
	}
	soon, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, _, err := tunnel.Read(soon); err == nil || soon.Err() != nil {
		t.Errorf("the tunnel is still open: %v", err)
	}
	if _, _, err := stuck.Read(soon); err == nil || soon.Err() != nil {
		t.Errorf("the stuck tunnel is still open: %v", err)
	}
	for { // It may have been asked for something.
		if _, _, err := relay.Read(soon); err != nil {
			break
		}
	}
	if soon.Err() != nil {
		t.Error("the relay is still open")
	}
	if err := phone.Call(soon, protocol.MethodPushStatus, nil, nil); err == nil {
		t.Error("the phone can still call the hub")
	}
	if conn, _, err := websocket.Dial(ctx, hub.WSURL()+"?ticket="+unused, nil); err == nil {
		_ = conn.CloseNow()
		t.Error("a ticket from before still works")
	}
	for name, other := range map[string]*client.Client{"the hub's own app": app, "another phone": fold} {
		if err := other.Call(ctx, protocol.MethodPushStatus, nil, nil); err != nil {
			t.Errorf("%s was signed out: %v", name, err)
		}
	}
	if holds, err := hub.Store().RemoteTokenHolds(ctx, paired.ID); err != nil || holds {
		t.Errorf("the token holds: %v, %v", holds, err)
	}
	if phones, err := hub.Store().PushPhones(ctx); err != nil || len(phones) > 0 {
		t.Errorf("after the phone was unpaired: %+v, %v", phones, err)
	}
}

// An answer for a machine that sleeps waits on the hub, without an event.
func TestAWaitingAnswerEndsThePush(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	h := newSleepyHub(t, protocol.SandboxProviderBoat, asksToRun("make"))
	card := h.askAndSleep()
	st := h.hub.Store()
	if err := st.RegisterPushPhone(ctx, store.PushPhone{PushPhone: protocol.PushPhone{ID: "pixel", System: "android"}, Token: "address"}, ""); err != nil {
		t.Fatal(err)
	}
	later := time.Now().Add(time.Hour) // The hub itself sends nothing before.
	if err := st.AddPush(ctx, store.PushEvent{Key: "request:" + card.Key(), HostID: h.hostID, ThreadID: card.ThreadID, RequestID: card.ID, At: later}, later); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.NextPush(ctx, later); err != nil {
		t.Fatal(err)
	}
	h.resolve(card.ID, protocol.RuntimeRequestResolution{Decision: "allow"})
	if p, _, err := st.NextPush(ctx, later); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("still on its way: %+v, %v", p, err)
	}
	h.awaitWake()
	h.wake()
}
