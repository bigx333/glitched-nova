package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

var errLineCut = errors.New("daemon connection lost")

// onceHub takes each command once, as the hub does by its receipts.
type onceHub struct {
	BaseBackend
	calls int
	gone  bool // it has no thread anymore
	ids   []string
	took  []protocol.MessageSendParams
	// before and after run as a call comes in, and as its answer goes out. An error
	// of theirs is what the app gets.
	before, after func(protocol.MessageSendParams) error
}

func (h *onceHub) SendMessage(_ context.Context, p protocol.MessageSendParams) (protocol.MessageSendResult, error) {
	h.calls++
	if h.before != nil {
		if err := h.before(p); err != nil {
			return protocol.MessageSendResult{}, err
		}
	}
	if !slices.Contains(h.ids, p.CommandID) {
		h.ids, h.took = append(h.ids, p.CommandID), append(h.took, p)
	}
	if h.after != nil {
		if err := h.after(p); err != nil {
			return protocol.MessageSendResult{}, err
		}
	}
	return protocol.MessageSendResult{Message: &protocol.Message{ID: "m-" + p.CommandID, Text: p.Text}, Run: &protocol.Run{ID: "r"}}, nil
}

func (h *onceHub) GetThread(_ context.Context, id string) (protocol.Thread, error) {
	if h.gone {
		return protocol.Thread{}, protocol.NewRPCError(protocol.ErrCodeNotFound, "thread not found", false)
	}
	return protocol.Thread{ID: id}, nil
}

func (h *onceHub) texts() (out []string) {
	for _, p := range h.took {
		out = append(out, p.Text)
	}
	return out
}

// device is what stays on the disk while apps come and go.
type device struct {
	file []byte
	err  error
}

func (d *device) open(t *testing.T, hub Backend) *AppState {
	t.Helper()
	st := NewAppState(hub)
	st.ActiveHub = HubProfileView{ID: "a"}
	st.Connection = ConnReconnecting
	var kept map[string][]UnsentMessage
	if len(d.file) > 0 {
		if err := json.Unmarshal(d.file, &kept); err != nil {
			t.Fatal(err)
		}
	}
	st.LoadUnsent(kept, func(all map[string][]UnsentMessage) error {
		if d.err != nil {
			return d.err
		}
		var err error
		d.file, err = json.Marshal(all)
		return err
	}, nil)
	st.ShowThreads([]protocol.Thread{{ID: "th", Title: "Parser", Status: protocol.ThreadStatusIdle}, {ID: "other", Status: protocol.ThreadStatusIdle}})
	return st
}

func connect(st *AppState) {
	st.SetConnection(ConnConnected)
	st.ShowThreads(st.Threads)
}

func post(st *AppState, threadID, text string) bool {
	return st.PostMessage(protocol.MessageSendParams{ThreadID: threadID, Text: text, Delivery: "queue", ModelID: "m1"}, nil, false, true)
}

func wantTexts(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func unsentTexts(st *AppState, threadID string) (out []string) {
	for _, m := range st.Unsent(threadID) {
		out = append(out, m.Text)
	}
	return out
}

func TestMessagesWaitForTheHub(t *testing.T) {
	hub, d := &onceHub{}, &device{}
	st := d.open(t, hub)
	post(st, "th", "one")
	post(st, "th", "two")
	post(st, "other", "elsewhere")
	if hub.calls != 0 || len(st.Toasts) != 0 || len(st.ActiveMessages["th"]) != 0 || len(st.ThreadErrors) != 0 {
		t.Fatalf("%d calls, toasts %+v", hub.calls, st.Toasts)
	}
	wantTexts(t, unsentTexts(st, "th"), "one", "two")
	if got := st.UnsentTitle("th"); got != "Goes out when the hub is back" {
		t.Errorf("title %q", got)
	}
	st.SetConnection(ConnConnected)
	if hub.calls != 0 {
		t.Error("sent before the hub said what goes on in the threads")
	}
	st.ShowThreads(st.Threads)
	wantTexts(t, hub.texts(), "elsewhere", "one", "two")
	if len(st.UnsentMessages) != 0 || hub.took[1].ModelID != "m1" || hub.took[1].Delivery != "queue" || hub.took[2].Delivery != "queue" {
		t.Errorf("left %+v, sent %+v", st.UnsentMessages, hub.took)
	}
	st.SetConnection(ConnReconnecting)
	connect(st)
	if hub.calls != 3 {
		t.Errorf("%d calls after another connection", hub.calls)
	}
}

// Wherever the app is closed, the hub ends up with each message once, in order.
func TestWaitingMessagesSurviveClosingTheApp(t *testing.T) {
	closed := errors.New("closed")
	for name, at := range map[string]func(h *onceHub, close func(string) func(protocol.MessageSendParams) error){
		"before the connection":         func(*onceHub, func(string) func(protocol.MessageSendParams) error) {},
		"before the hub has the first":  func(h *onceHub, c func(string) func(protocol.MessageSendParams) error) { h.before = c("one") },
		"before the first answer":       func(h *onceHub, c func(string) func(protocol.MessageSendParams) error) { h.after = c("one") },
		"before the hub has the second": func(h *onceHub, c func(string) func(protocol.MessageSendParams) error) { h.before = c("two") },
		"before the second answer":      func(h *onceHub, c func(string) func(protocol.MessageSendParams) error) { h.after = c("two") },
	} {
		t.Run(name, func(t *testing.T) {
			hub, d := &onceHub{}, &device{}
			st := d.open(t, hub)
			post(st, "th", "one")
			post(st, "th", "two")
			left := d.file
			closing := false
			at(hub, func(text string) func(protocol.MessageSendParams) error {
				closing = true
				return func(p protocol.MessageSendParams) error {
					if p.Text != text {
						return nil
					}
					left = d.file
					return closed
				}
			})
			if closing {
				connect(st)
			}
			next := (&device{file: left})
			hub.before, hub.after = nil, nil
			st = next.open(t, hub)
			for _, m := range st.Unsent("th") {
				if name == "before the first answer" && m.Text == "one" && (CanEditUnsent(m) || !m.MayHaveArrived) {
					t.Errorf("a message that may have arrived can be edited: %+v", m)
				}
			}
			connect(st)
			wantTexts(t, hub.texts(), "one", "two")
			if len(st.UnsentMessages) != 0 || string(next.file) != "{}" {
				t.Errorf("left %+v, file %s", st.UnsentMessages, next.file)
			}
		})
	}
}

// The line is cut with a message on its way, which the hub may have.
func TestMessageWhoseLineIsCut(t *testing.T) {
	for _, arrived := range []bool{false, true} {
		hub, d := &onceHub{}, &device{}
		st := d.open(t, hub)
		connect(st)
		cut := func(protocol.MessageSendParams) error {
			st.SetConnection(ConnReconnecting)
			return errLineCut
		}
		if arrived {
			hub.after = cut
		} else {
			hub.before = cut
		}
		post(st, "th", "one")
		hub.before, hub.after = nil, nil
		post(st, "th", "two")
		wantTexts(t, unsentTexts(st, "th"), "one", "two")
		if a := st.UnsentActions("th", st.Unsent("th")[0].CommandID); a.Again || a.Edit || !a.MayHaveArrived || len(st.Toasts) != 0 || len(st.ThreadErrors) != 0 {
			t.Errorf("actions %+v, toasts %+v", a, st.Toasts)
		}
		connect(st)
		wantTexts(t, hub.texts(), "one", "two")
		if len(st.UnsentMessages) != 0 {
			t.Errorf("left %+v", st.UnsentMessages)
		}
	}
}

// A line that is down can seem up until a call gets no answer.
func TestMessageWithoutAnswerGoesOutOverTheNextConnection(t *testing.T) {
	hub, d := &onceHub{}, &device{}
	st := d.open(t, hub)
	connect(st)
	hub.before = func(protocol.MessageSendParams) error { return context.DeadlineExceeded }
	post(st, "th", "one")
	if got := st.UnsentTitle("th"); got != "Not sent, or no answer came" || len(st.Toasts) != 1 || hub.calls != 1 {
		t.Fatalf("title %q, toasts %+v, %d calls", got, st.Toasts, hub.calls)
	}
	st.SetConnection(ConnReconnecting)
	if got := st.UnsentTitle("th"); got != "Goes out when the hub is back" {
		t.Errorf("title %q", got)
	}
	hub.before = nil
	connect(st)
	wantTexts(t, hub.texts(), "one")

	// The connection is back before the app hears that the old one was cut.
	hub.before = func(protocol.MessageSendParams) error {
		hub.before = nil
		st.SetConnection(ConnReconnecting)
		connect(st)
		return errLineCut
	}
	post(st, "th", "two")
	wantTexts(t, hub.texts(), "one", "two")
	if th, _ := st.FindThread("th"); th.Status != protocol.ThreadStatusWorking || len(st.UnsentMessages) != 0 {
		t.Errorf("thread %q, left %+v", th.Status, st.UnsentMessages)
	}
}

func TestRefusedMessageHoldsUpThoseBehindIt(t *testing.T) {
	hub, d := &onceHub{}, &device{}
	st := d.open(t, hub)
	post(st, "th", "one")
	post(st, "th", "two")
	hub.before = func(p protocol.MessageSendParams) error {
		if p.Text == "one" {
			return protocol.NewRPCError(protocol.ErrCodePrecondition, "the machine is gone", false)
		}
		return nil
	}
	connect(st)
	wantTexts(t, hub.texts())
	if st.UnsentTitle("th") != "Not sent" || st.UnsentReason("th") != "the machine is gone" || len(st.Toasts) != 1 || !strings.Contains(st.Toasts[0].Title, "Parser") {
		t.Fatalf("%q, %q, %+v", st.UnsentTitle("th"), st.UnsentReason("th"), st.Toasts)
	}
	first, second := st.Unsent("th")[0].CommandID, st.Unsent("th")[1].CommandID
	if a, b := st.UnsentActions("th", first), st.UnsentActions("th", second); !a.Again || !a.Edit || b.Again || !b.Edit {
		t.Errorf("actions %+v and %+v", a, b)
	}
	st.SetConnection(ConnReconnecting)
	connect(st)
	if hub.calls != 1 {
		t.Errorf("a refused message went out again by itself")
	}
	if _, ok := st.TakeUnsentMessage("th", first); !ok {
		t.Fatal("can't discard it")
	}
	wantTexts(t, hub.texts(), "two")
}

func TestOldMessageAsksBeforeItGoesOut(t *testing.T) {
	hub, d := &onceHub{}, &device{}
	st := d.open(t, hub)
	post(st, "th", "one")
	post(st, "th", "two")
	st.UnsentMessages["th"][0].At = time.Now().Add(-25 * time.Hour)
	connect(st)
	if hub.calls != 0 || st.UnsentReason("th") != tooOldToSend || len(st.Toasts) != 1 {
		t.Fatalf("%d calls, %q", hub.calls, st.UnsentReason("th"))
	}
	st.SendUnsentAgain(protocol.MessageSendParams{ThreadID: "th", ModelID: "m2"}, st.Unsent("th")[0].CommandID, false)
	wantTexts(t, hub.texts(), "one", "two")
	if hub.took[0].ModelID != "m2" {
		t.Errorf("sent with %q", hub.took[0].ModelID)
	}
}

func TestSendAgainWhileTheHubIsAway(t *testing.T) {
	hub, d := &onceHub{}, &device{}
	st := d.open(t, hub)
	st.SaveUnsentMessage("th", UnsentMessage{CommandID: "c", Text: "one", HubID: "a"})
	if !st.SendUnsentAgain(protocol.MessageSendParams{ThreadID: "th"}, "c", false) || hub.calls != 0 || !st.GoesOut(st.Unsent("th")[0]) {
		t.Fatalf("%d calls, %+v", hub.calls, st.UnsentMessages)
	}
	connect(st)
	wantTexts(t, hub.texts(), "one")
}

func TestMessageWrittenWhileAnotherGoesOutComesAfterIt(t *testing.T) {
	hub, d := &onceHub{}, &device{}
	st := d.open(t, hub)
	post(st, "th", "one")
	hub.before = func(p protocol.MessageSendParams) error {
		if p.Text == "one" {
			post(st, "th", "two")
		}
		return nil
	}
	connect(st)
	wantTexts(t, hub.texts(), "one", "two")
}

func TestWaitingMessagesStayWithTheirHub(t *testing.T) {
	hub, d := &onceHub{}, &device{}
	st := d.open(t, hub)
	post(st, "th", "for a")
	st.SwitchToHub(HubProfileView{ID: "b"})
	connect(st)
	if hub.calls != 0 || len(st.Unsent("th")) != 0 {
		t.Fatalf("hub b got %d calls and shows %+v", hub.calls, st.Unsent("th"))
	}
	st.RemoveThread("th") // b's thread of that ID
	st.SetConnection(ConnReconnecting)
	st.SwitchToHub(HubProfileView{ID: "a"})
	connect(st)
	wantTexts(t, hub.texts(), "for a")

	st.SetConnection(ConnReconnecting)
	post(st, "th", "again")
	st.ForgetHubUnsent("a")
	if len(st.UnsentMessages) != 0 || string(d.file) != "{}" {
		t.Errorf("a removed hub keeps %+v", st.UnsentMessages)
	}
}

// What was written for a thread that is gone isn't.
func TestMessagesOfADeletedThreadGoToANewOne(t *testing.T) {
	check := func(t *testing.T, st *AppState, want string) {
		t.Helper()
		if got := st.Draft(NewThreadChat("")).Text; got != want || len(st.UnsentMessages) != 0 {
			t.Errorf("draft %q, left %+v", got, st.UnsentMessages)
		}
		if len(st.Toasts) != 1 || st.Toasts[0].ActionLabel != "Open draft" || st.Toasts[0].expires() {
			t.Errorf("toasts %+v", st.Toasts)
		}
	}
	hub, d := &onceHub{}, &device{}
	st := d.open(t, hub)
	post(st, "th", "one")
	post(st, "th", "two")
	st.RemoveThread("th")
	check(t, st, "one\n\ntwo")

	// Deleted while the app was away: the hub says so as it gets the message.
	hub, d = &onceHub{}, &device{}
	st = d.open(t, hub)
	post(st, "th", "one")
	hub.before = func(protocol.MessageSendParams) error {
		return protocol.NewRPCError(protocol.ErrCodeNotFound, "thread not found", false)
	}
	st.SetConnection(ConnConnected)
	st.ShowThreads(nil)
	check(t, st, "one")

	// The same with one that waits for the user.
	hub, d = &onceHub{gone: true}, &device{}
	st = d.open(t, hub)
	st.SaveUnsentMessage("th", UnsentMessage{CommandID: "c", Text: "refused", HubID: "a", Reason: "no"})
	st.SetConnection(ConnConnected)
	st.ShowThreads(nil)
	check(t, st, "refused")
}

// A message that can't be kept isn't said to wait.
func TestMessageThatCannotBeKept(t *testing.T) {
	hub, d := &onceHub{}, &device{}
	st := d.open(t, hub)
	d.err = errors.New("no space left")
	if post(st, "th", "one") || len(st.UnsentMessages) != 0 || len(st.Toasts) != 1 {
		t.Errorf("waits as %+v, toasts %+v", st.UnsentMessages, st.Toasts)
	}
	d.err = nil
	post(st, "th", "two")
	d.err = errors.New("no space left")
	if _, ok := st.TakeUnsentMessage("th", st.Unsent("th")[0].CommandID); ok || len(st.Unsent("th")) != 1 {
		t.Error("a message was taken back that a restart would send")
	}
	connect(st)
	if hub.calls != 0 || !st.UnsentActions("th", st.Unsent("th")[0].CommandID).Again || st.UnsentReason("th") != "no space left" {
		t.Errorf("%d calls without a note, waiting %+v", hub.calls, st.Unsent("th"))
	}
	d.err = nil
	st.SendUnsentAgain(protocol.MessageSendParams{ThreadID: "th"}, st.Unsent("th")[0].CommandID, false)
	wantTexts(t, hub.texts(), "two")

	// Another copy of the app has the list: this one sends, and keeps nothing.
	other := NewAppState(hub)
	other.LoadUnsent(nil, nil, errors.New("another copy"))
	other.Connection = ConnReconnecting
	if post(other, "th", "three") {
		t.Error("two copies keep messages")
	}
	connect(other)
	post(other, "th", "three")
	wantTexts(t, hub.texts(), "two", "three")
	hub.before = func(protocol.MessageSendParams) error { return context.DeadlineExceeded }
	post(other, "th", "four")
	hub.before = nil
	other.SetConnection(ConnReconnecting)
	connect(other)
	wantTexts(t, hub.texts(), "two", "three")
	if got := unsentTexts(other, "th"); len(got) != 1 || !other.UnsentActions("th", other.Unsent("th")[0].CommandID).Again {
		t.Errorf("the other copy shows %q", got)
	}
}

// A message that got no answer doesn't go out by itself after a newer one.
func TestUnansweredMessageThatANewerOnePassed(t *testing.T) {
	hub, d := &onceHub{}, &device{}
	st := d.open(t, hub)
	connect(st)
	hub.before = func(protocol.MessageSendParams) error { return context.DeadlineExceeded }
	post(st, "th", "one")
	hub.before = nil
	post(st, "th", "two")
	st.SetConnection(ConnReconnecting)
	connect(st)
	wantTexts(t, hub.texts(), "two")
	if a := st.UnsentActions("th", st.Unsent("th")[0].CommandID); !a.Again || !st.Unsent("th")[0].MayHaveArrived {
		t.Errorf("actions %+v", a)
	}
}

func TestLateFailureOfAMessageForARemovedHub(t *testing.T) {
	hub, d := &onceHub{}, &device{}
	st := d.open(t, hub)
	connect(st)
	hub.before = func(protocol.MessageSendParams) error {
		st.SwitchToHub(HubProfileView{ID: "b"})
		st.ForgetHubUnsent("a")
		return errLineCut
	}
	post(st, "th", "one")
	if len(st.UnsentMessages) != 0 || string(d.file) != "{}" || len(st.Toasts) != 0 {
		t.Errorf("left %+v, file %s, toasts %+v", st.UnsentMessages, d.file, st.Toasts)
	}
}

func TestEditAWaitingMessage(t *testing.T) {
	hub, d := &onceHub{}, &device{}
	st := d.open(t, hub)
	post(st, "th", "one")
	post(st, "th", "two")
	got, ok := st.EditUnsent("th", st.Unsent("th")[0].CommandID)
	if !ok || got.Text != "one" {
		t.Fatalf("draft %+v", got)
	}
	connect(st)
	wantTexts(t, hub.texts(), "two")
}

// An answer can also come late, when the hub has a newer message already.
func TestLateFailureOfAMessageThatANewerOnePassed(t *testing.T) {
	hub, d := &onceHub{}, &device{}
	st := d.open(t, hub)
	connect(st)
	hub.before = func(protocol.MessageSendParams) error {
		hub.before = nil
		post(st, "th", "two")
		return context.DeadlineExceeded
	}
	post(st, "th", "one")
	st.SetConnection(ConnReconnecting)
	connect(st)
	wantTexts(t, hub.texts(), "two")
	if !st.UnsentActions("th", st.Unsent("th")[0].CommandID).Again {
		t.Error("it can't be sent again")
	}
	st = d.open(t, hub)
	connect(st)
	wantTexts(t, hub.texts(), "two")
	st.SendUnsentAgain(protocol.MessageSendParams{ThreadID: "th"}, st.Unsent("th")[0].CommandID, false)
	wantTexts(t, hub.texts(), "two", "one")
}

func TestANewerMessageOnAnotherHubPassesNone(t *testing.T) {
	st := (&device{}).open(t, &onceHub{})
	st.UnsentMessages = map[string][]UnsentMessage{"th": {
		{CommandID: "a", HubID: "a", Waiting: true, NoAnswer: true},
		{CommandID: "b", HubID: "b", Sending: true},
	}}
	st.SentUnsent("th", "b")
	if m := st.UnsentMessages["th"]; len(m) != 1 || !m[0].Waiting || m[0].Passed {
		t.Errorf("left %+v", m)
	}
}

// Once it is sent, a restart must not offer it for editing.
func TestSendAgainThatCannotBeKept(t *testing.T) {
	hub, d := &onceHub{}, &device{}
	st := d.open(t, hub)
	post(st, "th", "one")
	d.err = errors.New("no space left")
	connect(st)
	id := st.Unsent("th")[0].CommandID
	st.SendUnsentAgain(protocol.MessageSendParams{ThreadID: "th"}, id, false)
	if hub.calls != 0 || !st.UnsentActions("th", id).Again {
		t.Errorf("%d calls, left %+v", hub.calls, st.UnsentMessages)
	}
}

// The status that shows can be older than the thread's.
func TestAQueuedMessageStaysOneThatQueues(t *testing.T) {
	for _, delivery := range []string{"queue", "steer"} {
		hub := &onceHub{}
		st := (&device{}).open(t, hub)
		var got string
		hub.before = func(p protocol.MessageSendParams) error { got = p.Delivery; return nil }
		st.PostMessage(protocol.MessageSendParams{ThreadID: "th", Text: "one", Delivery: delivery}, nil, false, true)
		connect(st)
		if want := map[string]string{"queue": "queue", "steer": "auto"}[delivery]; got != want {
			t.Errorf("%s went as %q", delivery, got)
		}
	}
}

// The connection can be back before the answer to the newer message shows.
func TestReconnectBeforeTheAnswerToANewerMessage(t *testing.T) {
	hub := &onceHub{}
	st := (&device{}).open(t, hub)
	connect(st)
	hub.before = func(protocol.MessageSendParams) error { return context.DeadlineExceeded }
	post(st, "th", "one")
	hub.before = func(protocol.MessageSendParams) error {
		hub.before = nil
		st.SetConnection(ConnReconnecting)
		connect(st)
		return nil
	}
	post(st, "th", "two")
	wantTexts(t, hub.texts(), "two")
	if m := st.Unsent("th"); len(m) != 1 || !st.UnsentActions("th", m[0].CommandID).Again {
		t.Errorf("left %+v", m)
	}
}

func TestSendThatCannotBeKeptWarnsOncePerCause(t *testing.T) {
	hub, d := &onceHub{}, &device{}
	st := d.open(t, hub)
	connect(st)
	full, locked := errors.New("no space left"), errors.New("read-only")
	for i, tc := range []struct {
		err    error
		toasts int
	}{{full, 1}, {full, 1}, {locked, 2}, {full, 2}, {nil, 2}, {locked, 3}} {
		if d.err = nil; tc.err != nil {
			d.err = fmt.Errorf("write temp file %d: %w", i, tc.err)
		}
		post(st, "th", "text")
		if len(hub.took) != i+1 || len(st.Toasts) != tc.toasts {
			t.Errorf("%d: %d sent, toasts %+v", i, len(hub.took), st.Toasts)
		}
	}
	if !strings.Contains(st.Toasts[0].Body, "no space left") {
		t.Errorf("toast %+v", st.Toasts[0])
	}

	// The same if there was no list from the start.
	hub = &onceHub{}
	st = d.open(t, hub)
	st.LoadUnsent(nil, nil, locked)
	connect(st)
	post(st, "th", "one")
	post(st, "th", "two")
	wantTexts(t, hub.texts(), "one", "two")
	if len(st.Toasts) != 1 || !strings.Contains(st.Toasts[0].Body, "read-only") {
		t.Errorf("toasts %+v", st.Toasts)
	}
}
