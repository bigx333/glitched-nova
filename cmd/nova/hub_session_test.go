//go:build !android && !ios

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/egoist/mygo"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/lifecycle"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/shell"
	"glitched-nova/internal/ui/state"
)

// lockedUI runs what is dispatched at once, one at a time, and lets a test
// look at the state in between.
type lockedUI struct{ sync.Mutex }

func (u *lockedUI) run(fn func()) {
	u.Lock()
	defer u.Unlock()
	fn()
}

func (u *lockedUI) eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		ok := false
		u.run(func() { ok = cond() })
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("not in time: %s", what)
}

func newSessionManager(t *testing.T, dataDir string) (*HubManager, *state.AppState, *lockedUI) {
	t.Helper()
	paths, err := lifecycle.ResolvePaths(lifecycle.PathConfig{DataDir: dataDir, EphemeralPort: true})
	if err != nil {
		t.Fatal(err)
	}
	ui := &lockedUI{}
	backend := newClientBackend(nil)
	backend.SetDispatcher(ui.run)
	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)
	mgr := newHubManager(hubManagerOptions{Backend: backend, State: st, Paths: paths, BuildID: "session-test"})
	st.Hubs = mgr
	t.Cleanup(func() { mgr.Close(false) })
	return mgr, st, ui
}

func TestHubOverrideCountsAsTheHubShown(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	first, second := startMockDaemon(t), startMockDaemon(t)

	mgr, _, _ := newSessionManager(t, dir)
	lastUsed, err := mgr.AddAndConnectHub(ctx, state.HubConnectParams{Name: "Last used", Address: first.URL(), Token: first.Tokens().Full, Activate: true})
	if err != nil {
		t.Fatal(err)
	}
	work, err := mgr.AddAndConnectHub(ctx, state.HubConnectParams{Name: "Work", Address: second.URL(), Token: second.Tokens().Full})
	if err != nil {
		t.Fatal(err)
	}
	mgr.Close(false)

	mgr, st, ui := newSessionManager(t, dir)
	if err := mgr.Start(ctx, &hubLaunchOverride{HubURL: "Work"}); err != nil {
		t.Fatal(err)
	}
	if _, active, err := mgr.ListHubs(ctx); err != nil || active != work.ID {
		t.Fatalf("ListHubs says %q is active, but Work (%s) is shown (%v)", active, work.ID, err)
	}

	// Adding it again without a name keeps its name.
	again, err := mgr.AddAndConnectHub(ctx, state.HubConnectParams{Address: second.URL(), Token: second.Tokens().Full})
	if err != nil || again.Name != "Work" || again.ID != work.ID {
		t.Fatalf("added again without a name: %+v, %v", again, err)
	}

	// Removing the hub used last leaves the one that is shown.
	if err := mgr.RemoveHub(ctx, lastUsed.ID); err != nil {
		t.Fatal(err)
	}
	ui.run(func() {
		if st.ActiveHub.ID != work.ID || st.Connection != state.ConnConnected {
			t.Fatalf("removing another hub switched to %+v (%v)", st.ActiveHub, st.Connection)
		}
	})
}

func TestHubPairFlagKeepsOneHubPerAddress(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	srv := startMockDaemon(t)
	admin := dialDaemon(t, srv, strings.TrimPrefix(srv.URL(), "http://"))
	for range 2 {
		pc, err := admin.HostPairCreate(ctx, protocol.HostPairCreateParams{})
		if err != nil {
			t.Fatal(err)
		}
		mgr, _, _ := newSessionManager(t, dir)
		if err := mgr.Start(ctx, &hubLaunchOverride{HubURL: srv.URL(), PairCode: pc.Code}); err != nil {
			t.Fatal(err)
		}
		mgr.Close(false)
	}
	hubs, _, err := client.NewHubStore(dir, newHubSecretStore(dir, false)).List()
	if err != nil || len(hubs) != 2 { // the local one and this
		t.Fatalf("two starts with --hub-pair saved %+v (%v)", hubs, err)
	}
}

func TestHubThatWasAwayAtTheStartIsTriedAgain(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	srv := startMockDaemon(t)
	proxy := newDroppableProxy(t, strings.TrimPrefix(srv.URL(), "http://"))
	mgr, st, ui := newSessionManager(t, t.TempDir())
	if _, err := mgr.store.Save(client.HubProfile{ID: "h", Name: "Away", Kind: client.HubKindRemote, Address: "http://" + proxy.ln.Addr().String()}, srv.Tokens().Full); err != nil {
		t.Fatal(err)
	}
	if err := mgr.store.SetActive("h"); err != nil {
		t.Fatal(err)
	}
	proxy.down.Store(true)
	if err := mgr.Start(ctx, nil); err == nil {
		t.Fatal("connected to a hub that is away")
	}
	proxy.down.Store(false)
	if err := mgr.RetryConnection(ctx); err != nil {
		t.Fatal(err)
	}
	ui.run(func() {
		if st.Connection != state.ConnConnected {
			t.Fatalf("connection is %v", st.Connection)
		}
	})
}

func TestHubThatDoesNotAnswerShowsAsDisconnected(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0") // takes connections and says nothing
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	mgr, st, ui := newSessionManager(t, t.TempDir())
	if _, err := mgr.store.Save(client.HubProfile{ID: "h", Name: "Silent", Kind: client.HubKindRemote, Address: "http://" + ln.Addr().String()}, "tok"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if err := mgr.SwitchHub(ctx, "h"); err == nil {
		t.Fatal("no error")
	}
	ui.run(func() {
		if st.Connection != state.ConnDisconnected || st.ConnectionError == "" || st.HubSwitching {
			t.Fatalf("connection %v, error %q, switching %v", st.Connection, st.ConnectionError, st.HubSwitching)
		}
	})
}

// scriptedHub answers RPC calls with a function. n counts the calls of a method.
type scriptedHub struct {
	srv    *httptest.Server
	answer func(method string, n int) (any, *protocol.RPCError)
	mu     sync.Mutex
	calls  map[string]int
	params map[string]string // of the last call
	events func(protocol.RealtimeEvent)
	end    func() // the event stream, but not the connection
}

func newScriptedHub(t *testing.T, answer func(method string, n int) (any, *protocol.RPCError)) *scriptedHub {
	t.Helper()
	h := &scriptedHub{answer: answer, calls: map[string]int{}, params: map[string]string{}}
	h.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		send := func(resp protocol.Response) {
			raw, _ := json.Marshal(resp)
			_ = conn.Write(r.Context(), websocket.MessageText, append(raw, '\n'))
		}
		for {
			_, data, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var req protocol.Request
			if json.Unmarshal(bytes.TrimSpace(data), &req) != nil || req.Cancel || req.Ack > 0 {
				continue
			}
			if req.Method == protocol.MethodSubscribeEvents {
				h.mu.Lock()
				h.events = func(ev protocol.RealtimeEvent) {
					raw, _ := json.Marshal(ev)
					send(protocol.Response{ID: req.ID, Item: raw})
				}
				h.end = func() { send(protocol.Response{ID: req.ID, Done: true}) }
				h.calls[req.Method]++
				h.mu.Unlock()
				continue
			}
			h.mu.Lock()
			h.calls[req.Method]++
			h.params[req.Method] = string(req.Params)
			n := h.calls[req.Method]
			h.mu.Unlock()
			go func() {
				res, rpcErr := h.answer(req.Method, n)
				if rpcErr != nil {
					send(protocol.Response{ID: req.ID, Err: rpcErr})
					return
				}
				if res == nil {
					res = map[string]any{}
				}
				raw, _ := json.Marshal(res)
				send(protocol.Response{ID: req.ID, OK: raw})
			}()
		}
	}))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *scriptedHub) count(method string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls[method]
}

func (h *scriptedHub) dial(t *testing.T) (*clientBackend, *state.AppState, *lockedUI) {
	t.Helper()
	cli, err := client.New(client.Options{StaticConfig: &protocol.BootstrapConfig{
		HTTPURL: h.srv.URL, WSURL: strings.Replace(h.srv.URL, "http", "ws", 1) + "/ws",
		Token: "tok", Scope: protocol.ScopeFull, ProtocolVersion: protocol.ProtocolVersion,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := cli.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cli.Close() })
	ui := &lockedUI{}
	backend := newClientBackend(cli)
	backend.SetDispatcher(ui.run)
	st := state.NewAppState(backend)
	st.Sound.SetMuted(true)
	return backend, st, ui
}

func startSession(t *testing.T, b *clientBackend, st *state.AppState) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	b.startSession(ctx, ctx, st, "test", done)
}

func TestBusyHubIsAskedAgain(t *testing.T) {
	busy := &protocol.RPCError{Code: protocol.ErrCodeTimeout, Message: "busy"}
	hub := newScriptedHub(t, func(method string, n int) (any, *protocol.RPCError) {
		switch method {
		case protocol.MethodProjectList, protocol.MethodThreadList:
			if n <= 2 {
				return nil, busy
			}
			if method == protocol.MethodProjectList {
				return protocol.ProjectListResult{Projects: []protocol.Project{{ID: "p"}}}, nil
			}
		case protocol.MethodTagList:
			return protocol.TagListResult{Tags: []protocol.Tag{{ID: "t"}}}, nil
		case protocol.MethodIssueList:
			return nil, &protocol.RPCError{Code: protocol.ErrCodeUnsupported, Message: "unknown method"}
		}
		return nil, nil
	})
	b, st, ui := hub.dial(t)
	b.askAgainAfter = 20 * time.Millisecond
	startSession(t, b, st)
	ui.run(func() {
		if len(st.Tags) != 1 {
			t.Fatal("what did arrive isn't shown, since projects and threads didn't")
		}
	})
	ui.eventually(t, "projects of a hub that was busy", func() bool { return len(st.Projects) == 1 })
	time.Sleep(100 * time.Millisecond)
	if n := hub.count(protocol.MethodIssueList); n != 1 {
		t.Fatalf("asked %d times for what the hub doesn't know", n)
	}
}

func TestChangeDuringTheFirstReadingIsShown(t *testing.T) {
	release := make(chan struct{})
	hub := newScriptedHub(t, func(method string, n int) (any, *protocol.RPCError) {
		switch method {
		case protocol.MethodTagList:
			if n > 1 {
				return protocol.TagListResult{Tags: []protocol.Tag{{ID: "new"}}}, nil
			}
		case protocol.MethodHostList: // a machine that takes its time
			<-release
		}
		return nil, nil
	})
	b, st, ui := hub.dial(t)
	go func() {
		defer close(release)
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline) && hub.count(protocol.MethodTagList) == 0; {
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		hub.mu.Lock()
		tell := hub.events
		hub.mu.Unlock()
		if tell != nil { // somebody else makes a tag, while the app still reads
			tell(protocol.RealtimeEvent{Type: protocol.RealtimeHint, Hint: &protocol.HintEvent{Table: protocol.TableTags, Op: protocol.HintInsert}})
		}
	}()
	startSession(t, b, st)
	ui.eventually(t, "the tag that was made during the first reading", func() bool { return len(st.Tags) == 1 })
}

// The connection can outlive its event stream. Without the stream nothing new
// would be shown, though the app says that it is connected.
func TestEventStreamThatEndsIsOpenedAgain(t *testing.T) {
	var made atomic.Bool
	hub := newScriptedHub(t, func(method string, _ int) (any, *protocol.RPCError) {
		if method == protocol.MethodTagList && made.Load() {
			return protocol.TagListResult{Tags: []protocol.Tag{{ID: "new"}}}, nil
		}
		return nil, nil
	})
	b, st, ui := hub.dial(t)
	startSession(t, b, st)
	hub.mu.Lock()
	end := hub.end
	hub.mu.Unlock()
	end()
	ui.eventually(t, "a second event stream", func() bool { return hub.count(protocol.MethodSubscribeEvents) == 2 })
	made.Store(true)
	hub.mu.Lock()
	tell := hub.events
	hub.mu.Unlock()
	tell(protocol.RealtimeEvent{Type: protocol.RealtimeHint, Hint: &protocol.HintEvent{Table: protocol.TableTags, Op: protocol.HintInsert}})
	ui.eventually(t, "the tag made after that", func() bool { return len(st.Tags) == 1 })
}

// The phone gives an attempt to connect a few seconds. What it had no time to
// read is read all the same.
func TestSessionReadsOnWhenTheCallerHasNoTimeLeft(t *testing.T) {
	hub := newScriptedHub(t, func(method string, _ int) (any, *protocol.RPCError) {
		if method == protocol.MethodTagList {
			return protocol.TagListResult{Tags: []protocol.Tag{{ID: "t"}}}, nil
		}
		return nil, nil
	})
	b, st, ui := hub.dial(t)
	caller, over := context.WithCancel(t.Context())
	over()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	b.startSession(caller, ctx, st, "test", done)
	ui.eventually(t, "what the hub has", func() bool { return len(st.Tags) == 1 })
}

// A list of a thread's requests can be older than what the app has already.
func TestSecondQuestionStaysWhileTheFirstIsRead(t *testing.T) {
	question := func(id string) protocol.RuntimeRequest {
		return protocol.RuntimeRequest{ID: id, ThreadID: "th", Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending}
	}
	var ask func(id string)
	hub := newScriptedHub(t, func(method string, _ int) (any, *protocol.RPCError) {
		if method == protocol.MethodRequestList {
			ask("second") // while the list is on its way
			return protocol.RequestListResult{Requests: []protocol.RuntimeRequest{question("first")}}, nil
		}
		return nil, nil
	})
	b, st, ui := hub.dial(t)
	ask = func(id string) {
		ui.run(func() {
			st.ApplyRealtimeEvent(protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{Kind: protocol.DeltaRuntimeRequest, ThreadID: "th",
				RuntimeRequest: &protocol.RuntimeRequestDelta{Request: question(id)}}})
		})
	}
	ask("first")
	r := newCDCRefresher(t.Context(), b, st)
	defer r.stop()
	if err := r.refreshTable(protocol.HintEvent{Table: protocol.TableRuntimeRequests, Scopes: protocol.HintScopes{ThreadID: "th"}}); err != nil {
		t.Fatal(err)
	}
	ui.run(func() {
		if n := len(st.PendingRequestsFor("th")); n != 2 {
			t.Fatalf("%d of 2 questions are left", n)
		}
	})
}

func TestDeletedVisualDoesNotHideAChange(t *testing.T) {
	r := &cdcRefresher{pending: make(map[string]protocol.HintEvent), wakeCh: make(chan struct{}, 1)}
	scopes := protocol.HintScopes{ThreadID: "th"}
	r.enqueue(protocol.HintEvent{Table: protocol.TableVisualArtifacts, Op: protocol.HintUpdate, EntityID: "a", Scopes: scopes})
	r.enqueue(protocol.HintEvent{Table: protocol.TableVisualArtifacts, Op: protocol.HintDelete, EntityID: "b", Scopes: scopes})
	for _, h := range r.pending {
		if h.Op != protocol.HintUpdate {
			t.Fatalf("what is read is %+v", h)
		}
	}
}

func TestForgottenMemoryIsReadToo(t *testing.T) {
	hub := newScriptedHub(t, func(string, int) (any, *protocol.RPCError) { return nil, nil })
	b, st, _ := hub.dial(t)
	if err := b.Hydrate(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	r := newCDCRefresher(t.Context(), b, st)
	defer r.stop()
	for _, when := range []string{"at the start", "after a change"} {
		hub.mu.Lock()
		got := hub.params[protocol.MethodMemoryList]
		hub.params[protocol.MethodMemoryList] = ""
		hub.mu.Unlock()
		if !strings.Contains(got, `"includeForgotten":true`) {
			t.Errorf("%s the app asks for memory with %s", when, got)
		}
		_ = r.refreshTable(protocol.HintEvent{Table: protocol.TableMemoryTopics})
	}
}

func TestQuestionAskedWhileTheLinkWasDownIsToldOf(t *testing.T) {
	var mu sync.Mutex
	open := []protocol.RuntimeRequest{{ID: "old", ThreadID: "th", Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending, Title: "old"}}
	threads := []protocol.Thread{{ID: "th"}}
	hub := newScriptedHub(t, func(method string, _ int) (any, *protocol.RPCError) {
		mu.Lock()
		defer mu.Unlock()
		switch method {
		case protocol.MethodRequestList:
			return protocol.RequestListResult{Requests: open}, nil
		case protocol.MethodThreadList:
			return protocol.ThreadListResult{Threads: threads}, nil
		case protocol.MethodSettingsGet:
			return protocol.AppPreferences{SystemNotifications: true}, nil
		}
		return nil, nil
	})
	b, st, ui := hub.dial(t)
	var told []string
	b.SetNotifyFunc(func(_, _, body, _ string) { told = append(told, body) })
	read := func() {
		t.Helper()
		if err := b.Hydrate(t.Context(), st); err != nil {
			t.Fatal(err)
		}
	}
	read()
	mu.Lock()
	open = append(open, protocol.RuntimeRequest{ID: "new", ThreadID: "th2", Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending, Title: "new"})
	mu.Unlock()
	// The client's first read after reconnecting needs a thread lookup.
	read()
	ui.eventually(t, "the notification", func() bool { return len(told) != 0 })

	// The stream reads the same questions with both threads listed.
	// Any repeat notification now runs on the UI before Hydrate returns.
	mu.Lock()
	threads = append(threads, protocol.Thread{ID: "th2"})
	mu.Unlock()
	read()
	ui.run(func() {
		if _, ok := st.FindThread("th2"); !ok {
			t.Fatal("the second read didn't list the new thread")
		}
		if len(told) != 1 || told[0] != "new" {
			t.Fatalf("told of %q, want only the new question", told)
		}
	})
}

// A request can come as an event, in a list of the thread's requests and in the
// list after a break of the link, in any order. The user hears of it once, but
// not of one that was there before the app and that the hub repeats later.
func TestQuestionIsToldOfOnce(t *testing.T) {
	event := func(b *clientBackend, st *state.AppState, req protocol.RuntimeRequest) {
		ev := protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
			Kind: protocol.DeltaRuntimeRequest, ThreadID: "th", RuntimeRequest: &protocol.RuntimeRequestDelta{Request: req},
		}}
		st.ApplyRealtimeEvent(ev)
		b.handleSideEffectsOnUI(st, ev, nil)
	}
	for order, want := range map[string]int{
		"hydrate ask event list hydrate": 1,
		"hydrate ask list event hydrate": 1,
		"hydrate ask hydrate event list": 1,
		"hydrate ask list hydrate":       1,
		"ask hydrate event event list":   1, // Asked while the app read its first list.
		"ask hydrate list hydrate":       0,
		"ask hydrate linkback event":     0,
	} {
		t.Run(order, func(t *testing.T) {
			req := protocol.RuntimeRequest{ID: "new", ThreadID: "th", Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending, Title: "new"}
			var mu sync.Mutex
			var open []protocol.RuntimeRequest
			hub := newScriptedHub(t, func(method string, _ int) (any, *protocol.RPCError) {
				mu.Lock()
				defer mu.Unlock()
				switch method {
				case protocol.MethodRequestList:
					return protocol.RequestListResult{Requests: open}, nil
				case protocol.MethodThreadList:
					return protocol.ThreadListResult{Threads: []protocol.Thread{{ID: "th", Title: "T"}}}, nil
				case protocol.MethodSettingsGet:
					return protocol.AppPreferences{SystemNotifications: true}, nil
				}
				return nil, nil
			})
			b, st, ui := hub.dial(t)
			told := 0
			b.SetNotifyFunc(func(_, _, _, _ string) { told++ })
			r := newCDCRefresher(t.Context(), b, st)
			defer r.stop()
			for _, way := range strings.Fields(order) {
				var err error
				switch way {
				case "ask":
					mu.Lock()
					open = []protocol.RuntimeRequest{req}
					mu.Unlock()
				case "linkback":
					b.linkIsBack()
				case "event":
					ui.run(func() { event(b, st, req) })
				case "list":
					err = r.refreshTable(protocol.HintEvent{Table: protocol.TableRuntimeRequests, Scopes: protocol.HintScopes{ThreadID: "th"}})
				case "hydrate":
					err = b.Hydrate(t.Context(), st)
				}
				if err != nil {
					t.Fatal(err)
				}
				if way == "list" { // It reaches the UI a little later.
					ui.eventually(t, "the list", func() bool { return len(st.PendingRequestsFor("th")) == 1 })
				}
			}
			ui.run(func() {
				if told != want {
					t.Errorf("told of it %d times, want %d", told, want)
				}
			})
		})
	}
}

func TestQuestionsOfTwoThreadsWithOneIDAreBothToldOf(t *testing.T) {
	b, st, told := newClientBackend(nil), state.NewAppState(nil), 0
	st.Preferences.SystemNotifications = true
	b.SetNotifyFunc(func(_, _, _, _ string) { told++ })
	for _, tid := range []string{"one", "two", "one"} {
		b.handleSideEffectsOnUI(st, protocol.RealtimeEvent{Type: protocol.RealtimeDelta, Delta: &protocol.DeltaEvent{
			Kind: protocol.DeltaRuntimeRequest, ThreadID: tid, RuntimeRequest: &protocol.RuntimeRequestDelta{
				Request: protocol.RuntimeRequest{ID: "same", ThreadID: tid, Kind: protocol.RequestKindClarify, Status: protocol.RequestStatusPending}},
		}}, nil)
	}
	if told != 2 {
		t.Errorf("told %d times of the questions of two threads, want 2", told)
	}
}

func TestClosingTheWindowAsksWhileItIsStillThere(t *testing.T) {
	shell.SetKeepRunningAfterQuit(false)
	st := state.NewAppState(nil)
	st.TrackUnsaved("files", func() []string { return []string{"notes.md"} })
	var agree func()
	quit := 0
	g := &quitGuard{
		state:   func() *state.AppState { return st },
		quit:    func() { quit++ },
		confirm: func(_ *state.AppState, onConfirm func()) { agree = onConfirm },
	}
	e := &mygo.CloseEvent{}
	if g.windowClose(e); !e.DefaultPrevented() || agree == nil || quit != 0 {
		t.Fatal("the window closed before the app asked")
	}
	if agree(); quit != 1 {
		t.Fatal("agreeing doesn't quit")
	}
	e = &mygo.CloseEvent{}
	if g.windowClose(e); e.DefaultPrevented() {
		t.Fatal("asks again after the user agreed")
	}
}

// A hub that can't reach a thread's machine says that its answer is a copy, also
// as it has nothing newer than the app, which then shows its own copy.
func TestCopyOfTheHubStaysACopy(t *testing.T) {
	hub := newScriptedHub(t, func(method string, n int) (any, *protocol.RPCError) {
		switch {
		case method != protocol.MethodMessageList:
			return nil, protocol.NewRPCError(protocol.ErrCodeUnsupported, method, false)
		case n == 1:
			return protocol.MessageListResult{Messages: []protocol.Message{{ID: "m", ThreadID: "t", Role: protocol.RoleUser, Text: "hello", CreatedAt: time.Now()}}, HighSeq: 7}, nil
		}
		return protocol.MessageListResult{HighSeq: 7, Unchanged: true, Cached: n == 2}, nil
	})
	b, _, _ := hub.dial(t)
	b.SetClientCachePath(filepath.Join(t.TempDir(), client.ClientCacheFileName))
	b.SetActiveHubKey("hub")
	defer b.CloseClientCache()
	for i, want := range []bool{false, true, false} {
		res, err := b.ListMessages(t.Context(), protocol.MessageListParams{ThreadID: "t", Limit: 200})
		if err != nil || len(res.Messages) != 1 || res.Cached != want || res.OwnCopy {
			t.Fatalf("answer %d: %d messages, cached %v, own copy %v, %v; want 1, %v", i+1, len(res.Messages), res.Cached, res.OwnCopy, err, want)
		}
	}
	b.SetClient(nil)
	if res, err := b.ListMessages(t.Context(), protocol.MessageListParams{ThreadID: "t", Limit: 200}); err != nil || !res.Cached || !res.OwnCopy {
		t.Fatalf("without the hub: cached %v, own copy %v, %v; want the app's own", res.Cached, res.OwnCopy, err)
	}
}

// The hub says that the chat has no earlier messages, but the app's copy has it
// that there are more. The copy may lack them, so the app reads all again, once.
func TestCopyThatLacksMessagesIsReadAgain(t *testing.T) {
	msg := func(i int) protocol.Message {
		return protocol.Message{ID: fmt.Sprint("m", i), ThreadID: "t", Role: protocol.RoleUser, Text: "hello", CreatedAt: time.Unix(int64(i), 0)}
	}
	hub := newScriptedHub(t, func(method string, n int) (any, *protocol.RPCError) {
		switch {
		case method != protocol.MethodMessageList:
			return nil, protocol.NewRPCError(protocol.ErrCodeUnsupported, method, false)
		case n == 1:
			return protocol.MessageListResult{Messages: []protocol.Message{msg(2)}, HasMore: true, HighSeq: 7}, nil
		case n == 3:
			return protocol.MessageListResult{Messages: []protocol.Message{msg(1), msg(2)}, HighSeq: 7}, nil
		case n > 4:
			t.Errorf("read %d times, want 4", n)
		}
		return protocol.MessageListResult{HighSeq: 7, Unchanged: true}, nil
	})
	b, _, _ := hub.dial(t)
	b.SetClientCachePath(filepath.Join(t.TempDir(), client.ClientCacheFileName))
	b.SetActiveHubKey("hub")
	defer b.CloseClientCache()
	for i, want := range []int{1, 2, 2} {
		res, err := b.ListMessages(t.Context(), protocol.MessageListParams{ThreadID: "t", Limit: 200})
		if err != nil || len(res.Messages) != want || res.HasMore != (i == 0) {
			t.Fatalf("answer %d: %d messages, more %v, %v; want %d", i+1, len(res.Messages), res.HasMore, err, want)
		}
	}
}

// A machine that is removed while its list is on the way stays away, however
// the app came to ask for the list.
func TestListOnItsWayDoesNotBringAMachineBack(t *testing.T) {
	refresh := func(table string) func(*testing.T, *clientBackend, *state.AppState) error {
		return func(t *testing.T, b *clientBackend, st *state.AppState) error {
			r := newCDCRefresher(t.Context(), b, st)
			t.Cleanup(r.stop)
			return r.refreshTable(protocol.HintEvent{Table: table})
		}
	}
	connect := func(t *testing.T, b *clientBackend, st *state.AppState) error { return b.Hydrate(t.Context(), st) }
	for name, load := range map[string]func(*testing.T, *clientBackend, *state.AppState) error{
		"connecting, hosts": connect,
		"connecting, boxes": connect,
		"hosts changed":     refresh(protocol.TableHosts),
		"sandboxes changed": refresh(protocol.TableSandboxes),
	} {
		t.Run(name, func(t *testing.T) {
			var remove, checkSaved func()
			var gone atomic.Bool
			// Only one list arrives at first, or else the other could hide a mistake.
			missing := map[string]string{"connecting, hosts": protocol.MethodSandboxList, "connecting, boxes": protocol.MethodHostList}[name]
			hub := newScriptedHub(t, func(method string, n int) (any, *protocol.RPCError) {
				if method != protocol.MethodHostList && method != protocol.MethodSandboxList {
					return nil, nil
				}
				if n == 1 && method == missing {
					return nil, &protocol.RPCError{Code: protocol.ErrCodeUnsupported, Message: "unknown method"}
				}
				if gone.Load() {
					checkSaved()
				}
				host, sandbox := "h", "sb"
				if gone.Load() {
					host, sandbox = "new", "new"
				}
				remove()
				if method == protocol.MethodHostList {
					return protocol.HostListResult{Hosts: []protocol.Host{{ID: "local"}, {ID: host}}}, nil
				}
				return protocol.SandboxListResult{Sandboxes: []protocol.SandboxInstance{{ID: sandbox, HostID: host}}}, nil
			})
			b, st, ui := hub.dial(t)
			b.SetClientCachePath(filepath.Join(t.TempDir(), client.ClientCacheFileName))
			b.SetActiveHubKey("hub")
			st.ActiveHub.ID = "hub"
			t.Cleanup(b.CloseClientCache)
			b.SetDispatcher(func(fn func()) {
				ui.run(func() {
					fn()
					if gone.Load() && (slices.ContainsFunc(st.Hosts, func(h protocol.Host) bool { return h.ID == "h" }) ||
						slices.ContainsFunc(st.Sandboxes, func(sb protocol.SandboxInstance) bool { return sb.ID == "sb" })) {
						t.Error("the removed machine shows again")
					}
				})
			})
			checkSaved = func() {
				ws, _ := b.LoadCachedWorkspace("hub")
				if slices.ContainsFunc(ws.Hosts, func(h protocol.Host) bool { return h.ID == "h" }) || slices.ContainsFunc(ws.Sandboxes, func(sb protocol.SandboxInstance) bool { return sb.ID == "sb" }) {
					t.Error("the removed machine was saved for the next start")
				}
			}
			remove = sync.OnceFunc(func() {
				ui.run(func() {
					gone.Store(true)
					st.RemoveSandbox("sb")
					st.MachineDeleted("h", "blue-box")
				})
			})
			if err := load(t, b, st); err != nil {
				t.Fatal(err)
			}
			ui.eventually(t, "the lists without the removed machine", func() bool {
				return len(st.Hosts) == 2 && st.Hosts[1].ID == "new" && len(st.Sandboxes) == 1 && st.Sandboxes[0].ID == "new"
			})
			ui.run(func() {
				ws, _ := b.LoadCachedWorkspace("hub")
				if len(ws.Hosts) != 2 || ws.Hosts[1].ID != "new" || len(ws.Sandboxes) != 1 || ws.Sandboxes[0].ID != "new" {
					t.Errorf("the next start shows %+v and %+v", ws.Hosts, ws.Sandboxes)
				}
			})
		})
	}
}

// A first read of the issues that fails is told, and one that worked replaces
// it. The list brings the states along.
func TestFirstReadOfTheIssuesFails(t *testing.T) {
	var broken atomic.Bool
	broken.Store(true)
	hub := newScriptedHub(t, func(method string, n int) (any, *protocol.RPCError) {
		switch {
		case method == protocol.MethodIssueStateList:
			return nil, &protocol.RPCError{Code: protocol.ErrCodeInvalidRequest, Message: "no"}
		case method == protocol.MethodIssueList && broken.Load():
			return nil, protocol.NewRPCError(protocol.ErrCodeNotFound, `unknown RPC method "issue.list"`, false)
		case method == protocol.MethodIssueList:
			return protocol.IssueListResult{States: []protocol.IssueState{{ID: "todo"}}}, nil
		}
		return nil, nil
	})
	b, st, ui := hub.dial(t)
	if err := b.Hydrate(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	ui.run(func() {
		if st.IssuesListed() || !strings.Contains(st.IssuesProblem(), "too old") {
			t.Errorf("listed %v, problem %q", st.IssuesListed(), st.IssuesProblem())
		}
	})
	broken.Store(false)
	if err := b.Hydrate(context.Background(), st); err != nil {
		t.Fatal(err)
	}
	ui.run(func() {
		if !st.IssuesListed() || st.IssuesProblem() != "" || len(st.IssueStates) != 1 {
			t.Errorf("listed %v, problem %q, states %v", st.IssuesListed(), st.IssuesProblem(), st.IssueStates)
		}
	})
}

// A busy hub is asked again; until it answers, the reason shows.
func TestIssuesOfABusyHub(t *testing.T) {
	release := make(chan struct{})
	hub := newScriptedHub(t, func(method string, n int) (any, *protocol.RPCError) {
		if method != protocol.MethodIssueList {
			return nil, nil
		}
		switch n {
		case 1:
			return nil, &protocol.RPCError{Code: protocol.ErrCodeInvalidRequest, Message: "first"}
		case 2:
			return nil, &protocol.RPCError{Code: protocol.ErrCodeInternal, Message: "second"}
		}
		<-release
		return protocol.IssueListResult{Issues: []protocol.Issue{{ID: "i"}}}, nil
	})
	b, st, ui := hub.dial(t)
	b.askAgainAfter = time.Millisecond
	startSession(t, b, st)
	b.askFor(protocol.HintEvent{Table: protocol.TableIssues, Op: protocol.HintUpdate})
	ui.eventually(t, "the failure of a later read", func() bool { return strings.Contains(st.IssuesProblem(), "second") })
	close(release)
	ui.eventually(t, "the issues", func() bool { return st.IssuesListed() && st.IssuesProblem() == "" })
}

// A list that still waits for the UI survives a later read that fails.
func TestFailedReadKeepsTheIssuesThatWait(t *testing.T) {
	hub := newScriptedHub(t, func(method string, n int) (any, *protocol.RPCError) {
		if method == protocol.MethodIssueList && n > 1 {
			return nil, &protocol.RPCError{Code: protocol.ErrCodeInternal, Message: "busy"}
		}
		return protocol.IssueListResult{Issues: []protocol.Issue{{ID: "i"}}}, nil
	})
	b, _, _ := hub.dial(t)
	var queued []func()
	b.SetDispatcher(func(fn func()) { queued = append(queued, fn) })
	st := state.NewAppState(b)
	r := &cdcRefresher{ctx: context.Background(), backend: b, state: st, forceCoalesceUI: true}
	hint := protocol.HintEvent{Table: protocol.TableIssues, Op: protocol.HintUpdate}
	if err := r.refreshTable(hint); err != nil {
		t.Fatal(err)
	}
	if err := r.refreshTable(hint); err == nil {
		t.Fatal("the second read worked")
	}
	for _, fn := range queued {
		fn()
	}
	if !st.IssuesListed() || len(st.Issues) != 1 || st.IssuesProblem() == "" {
		t.Errorf("listed %v, issues %v, problem %q", st.IssuesListed(), st.Issues, st.IssuesProblem())
	}
}
