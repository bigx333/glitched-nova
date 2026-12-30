package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

const tid = "t"

// hub answers message.list with the next of answers, and the last one again.
type hub struct {
	state.BaseBackend
	answers      []answer
	during       func() // runs once while messages load
	asked        int
	own          *protocol.MessageListResult // the app's own copy
	copy         protocol.MessageListResult  // the hub's
	copyErr      error                       // what asking for that ends with, once
	copies       int                         // how often that was asked for
	whileCopying func()                      // runs once while the hub's copy loads
}

type answer struct {
	res protocol.MessageListResult
	err error
}

func (h *hub) ListMessages(context.Context, protocol.MessageListParams) (protocol.MessageListResult, error) {
	a := h.answers[min(h.asked, len(h.answers)-1)]
	h.asked++
	if f := h.during; f != nil {
		h.during = nil
		f()
	}
	return a.res, a.err
}

func (h *hub) LoadCachedMessages(protocol.MessageListParams) (protocol.MessageListResult, bool) {
	if h.own == nil {
		return protocol.MessageListResult{}, false
	}
	return *h.own, true
}

func (h *hub) FetchHubCachedMessages(_ context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	h.copies++
	res, err := h.copy, h.copyErr
	h.copyErr = nil
	if f := h.whileCopying; f != nil {
		h.whileCopying = nil
		f()
	}
	return res, err
}

func page(cached bool, texts ...string) protocol.MessageListResult {
	res := protocol.MessageListResult{Cached: cached, Messages: []protocol.Message{}}
	for i, text := range texts {
		res.Messages = append(res.Messages, protocol.Message{ID: fmt.Sprint("m", i), ThreadID: tid, Role: protocol.RoleUser, Status: "complete", Text: text, CreatedAt: time.Unix(int64(i+1), 0)})
	}
	return res
}

// newChat is a chat on a sandbox that is awake.
func newChat(t *testing.T, h *hub) (*state.AppState, *History) {
	t.Helper()
	st := state.NewAppState(h)
	st.Sound.SetMuted(true)
	st.Connection = state.ConnConnected
	st.UpsertThread(protocol.Thread{ID: tid, HostID: "box", Status: protocol.ThreadStatusIdle})
	setBox(st, "running", protocol.HostStatusOnline, "")
	return st, NewHistory(st, tid)
}

func setBox(st *state.AppState, vm string, conn protocol.HostStatus, lastErr string) {
	st.SetHosts(protocol.HostListResult{Hosts: []protocol.Host{{
		ID: "box", Name: "Box", Kind: protocol.HostKindSandbox, Enabled: true, Status: conn, LastError: lastErr,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "box", SandboxState: vm},
	}}})
}

func shown(st *state.AppState) (texts []string) {
	for _, m := range st.ActiveMessages[tid] {
		texts = append(texts, m.Text)
	}
	return texts
}

func wantShown(t *testing.T, st *state.AppState, want ...string) {
	t.Helper()
	if got := shown(st); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("the chat shows %q, want %q", got, want)
	}
}

func TestLoadsOnce(t *testing.T) {
	h := &hub{answers: []answer{{res: page(false, "hello")}}}
	st, hist := newChat(t, h)
	loaded := 0
	hist.OnLoaded = func() { loaded++ }
	if !hist.Loading() {
		t.Error("a chat that was never read doesn't count as loading")
	}
	hist.Ensure()
	hist.Ensure()
	wantShown(t, st, "hello")
	if h.asked != 1 || loaded != 1 || hist.Loading() || hist.Notice() != (Notice{}) {
		t.Errorf("asked %d times, loaded %d, loading %v, notice %+v", h.asked, loaded, hist.Loading(), hist.Notice())
	}
}

// The app's own copy shows without the hub, which then has the last word.
func TestOwnCopyComesFirst(t *testing.T) {
	own := page(true, "old")
	h := &hub{own: &own, answers: []answer{{res: page(false, "old", "new")}}}
	st, hist := newChat(t, h)
	st.Connection = state.ConnReconnecting
	hist.Ensure()
	wantShown(t, st, "old")
	if h.asked != 0 || hist.Notice() != (Notice{}) {
		t.Errorf("without the hub: asked %d times, notice %+v", h.asked, hist.Notice())
	}
	st.Connection = state.ConnConnected
	hist.Ensure()
	wantShown(t, st, "old", "new")
}

// Messages load again after each event that may have made them incomplete.
func TestLoadsAgainWhenSomeMayBeMissing(t *testing.T) {
	h := &hub{answers: []answer{{res: page(false, "a")}, {res: page(false, "a", "b")}}}
	st, hist := newChat(t, h)
	hist.Ensure()
	st.NoteEventStreamStarted()
	hist.Ensure()
	wantShown(t, st, "a", "b")
	st.Connection = state.ConnReconnecting
	hist.Ensure()
	st.Connection = state.ConnConnected
	hist.Ensure()
	hist.Ensure()
	if h.asked != 3 {
		t.Errorf("asked %d times, want 3", h.asked)
	}
	st.UpsertThread(protocol.Thread{ID: tid, HostID: "other box", Status: protocol.ThreadStatusIdle})
	hist.Ensure()
	if h.asked != 4 {
		t.Errorf("asked %d times, want the thread's new machine to be asked too", h.asked)
	}
}

// A load from before the event stream started again ends last. It must not
// take newer messages away.
func TestOldLoadDoesNotWin(t *testing.T) {
	h := &hub{answers: []answer{{res: page(false, "a")}, {res: page(false, "a", "b")}}}
	st, hist := newChat(t, h)
	h.during = func() {
		st.NoteEventStreamStarted()
		hist.Ensure()
		wantShown(t, st, "a", "b")
	}
	hist.Ensure()
	wantShown(t, st, "a", "b")
}

// The hub stores text a moment after it sends it, so a chat on screen waits that
// long before it reads what it missed, once for all that it missed meanwhile.
func TestWaitsForTheHubToStoreText(t *testing.T) {
	h := &hub{answers: []answer{{res: page(false, "a")}, {res: page(false, "a", "b")}}}
	st, hist := newChat(t, h)
	var later []func()
	hist.view = newView(func(d time.Duration, fn func()) func() {
		if d != storePause {
			t.Errorf("waits %v", d)
		}
		later = append(later, fn)
		return func() {}
	})
	hist.Ensure()
	st.NoteEventStreamStarted()
	hist.Ensure()
	st.NoteEventStreamStarted()
	hist.Ensure()
	if h.asked != 1 || len(later) != 1 {
		t.Fatalf("asked %d times, %d loads to come; want 1 and 1", h.asked, len(later))
	}
	later[0]()
	wantShown(t, st, "a", "b")
}

func TestOtherHubsMessagesAreDropped(t *testing.T) {
	h := &hub{answers: []answer{{res: page(false, "of the hub before")}, {res: page(false)}}}
	st, hist := newChat(t, h)
	h.during = st.ResetForHubSwitch
	hist.Ensure()
	wantShown(t, st)
	st.Connection = state.ConnConnected
	hist.Ensure()
	if h.asked != 1 {
		t.Errorf("asked %d times, want no question about a thread that the new hub doesn't have", h.asked)
	}
	st.UpsertThread(protocol.Thread{ID: tid})
	hist.Ensure()
	if h.asked != 2 {
		t.Errorf("asked %d times, want the new hub to be asked too", h.asked)
	}
}

func TestClosedChatTakesNothing(t *testing.T) {
	h := &hub{answers: []answer{{res: page(false, "late")}}}
	st, hist := newChat(t, h)
	h.during = hist.Close
	hist.Ensure()
	wantShown(t, st)
	// As a compaction that ends once the chat is closed does.
	hist.Reload()
	hist.TryAgain()
	wantShown(t, st)
	if h.asked != 1 {
		t.Errorf("asked %d times, want 1", h.asked)
	}
}

// What a chat waits for, and what it loads, ends with its view: a reread after
// lost text, a try after a failure, and the answer of a load under way. The hub
// that the app moved to is never asked for the chat of the one before.
func TestNothingFollowsAClosedView(t *testing.T) {
	missed := func(st *state.AppState) { st.NoteEventStreamStarted() }
	for name, leaves := range map[string]func(*state.AppState, *History){
		"closed":                 func(_ *state.AppState, hist *History) { hist.leave() },
		"on another hub":         func(st *state.AppState, _ *History) { st.ResetForHubSwitch() },
		"closed, on another hub": func(st *state.AppState, hist *History) { hist.leave(); st.ResetForHubSwitch() },
	} {
		for _, failing := range []bool{false, true} {
			h := &hub{answers: []answer{{res: page(false, "a")}}}
			if failing {
				h.answers = []answer{{err: errors.New("no")}}
			}
			st, hist := newChat(t, h)
			var later []func()
			hist.view = newView(func(_ time.Duration, fn func()) func() {
				later = append(later, fn)
				return func() {} // it may be too late to cancel
			})
			hist.Ensure()
			if !failing {
				missed(st)
				hist.Ensure()
			}
			if len(later) != 1 {
				t.Fatalf("%s, failing %v: %d loads to come, want 1", name, failing, len(later))
			}
			asked := h.asked
			leaves(st, hist)
			st.Connection = state.ConnConnected
			st.UpsertThread(protocol.Thread{ID: tid}) // the same thread, as on the hub before
			v := hist.view
			later[0]()
			if v != nil && len(v.waits) != 0 {
				t.Errorf("%s, failing %v: the view keeps %d waits that are over", name, failing, len(v.waits))
			}
			if h.asked != asked {
				t.Errorf("%s, failing %v: a load that was to come ran", name, failing)
			}
			// Opened again, it loads what it missed.
			hist.Ensure()
			if h.asked != asked+1 {
				t.Errorf("%s, failing %v: asked %d times once opened again, want 1", name, failing, h.asked-asked)
			}
		}
	}

	h := &hub{answers: []answer{{res: page(false, "late")}}}
	st, hist := newChat(t, h)
	h.during = hist.leave
	hist.Ensure()
	wantShown(t, st)
}

// A view that goes before its first read was due leaves it out.
func TestViewThatIsGoneAtOnceReadsNothing(t *testing.T) {
	h := &hub{answers: []answer{{res: page(false, "a")}}}
	_, hist := newChat(t, h)
	gone := newView(nil)
	hist.view = gone
	hist.leave()
	hist.open(gone)
	hist.view = newView(nil)
	hist.open(gone)
	if h.asked != 0 {
		t.Errorf("asked %d times for a view that is gone", h.asked)
	}
	hist.open(hist.view)
	if h.asked != 1 {
		t.Errorf("asked %d times for the view that is there, want 1", h.asked)
	}
}

// twoHubs moves to the hub "B" before the app shows that.
type twoHubs struct {
	state.BaseBackend
	pinned string
	active *atomic.Value
}

func (h *twoHubs) PinHub(shown state.HubProfileView) state.Backend {
	return &twoHubs{pinned: shown.ID, active: h.active}
}

func (h *twoHubs) ListMessages(_ context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	if active := h.active.Load(); h.pinned != active {
		return page(false, "of "+active.(string)), state.ErrBackendUnavailable
	}
	return page(false, p.ThreadID+" of "+h.pinned), nil
}

func (h *twoHubs) LoadCachedMessages(protocol.MessageListParams) (protocol.MessageListResult, bool) {
	return page(true, "copy of "+h.pinned), true
}

func (h *twoHubs) FetchHubCachedMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	return h.ListMessages(ctx, p)
}

// A load that waits while the app moves to another hub stays on its own. It
// shares nothing with the chat, which goes on meanwhile.
func TestLoadStaysOnItsHub(t *testing.T) {
	for _, asleep := range []bool{false, true} {
		hubs := &twoHubs{active: &atomic.Value{}}
		hubs.active.Store("A")
		st, hist := newChat(t, &hub{})
		st.Backend, st.ActiveHub = hubs, state.HubProfileView{ID: "A"}
		if asleep {
			setBox(st, "stopped", protocol.HostStatusStopped, "")
		}
		begin, done := make(chan struct{}), make(chan func(), 2)
		hist.run = func(_ time.Duration, work func(context.Context) error, apply func(error)) {
			go func() {
				<-begin
				err := work(t.Context())
				done <- func() { apply(err) }
			}()
		}
		hist.Ensure()
		wantShown(t, st, "copy of A")
		hubs.active.Store("B")
		close(begin)
		st.ResetForHubSwitch()
		st.ActiveHub = state.HubProfileView{ID: "B"}
		st.Connection = state.ConnConnected
		st.UpsertThread(protocol.Thread{ID: tid})
		hist.Ensure()
		wantShown(t, st, "copy of B")
		for range 2 {
			(<-done)()
		}
		wantShown(t, st, "t of B")
	}
}

// A failed load is tried again, three times in all, and says why it failed from
// the first time on.
func TestFailedLoad(t *testing.T) {
	defer func(d time.Duration) { RetryPause = d }(RetryPause)
	RetryPause = 0
	h := &hub{answers: []answer{{err: errors.New("no answer from Box")}}}
	st, hist := newChat(t, h)
	hist.Ensure()
	if n := hist.Notice(); hist.Loading() || n.Title != "The messages couldn't be loaded" || n.Detail != "no answer from Box" || n.Action != "Try again" || n.HostID != "" {
		t.Errorf("after a failure: loading %v, %+v", hist.Loading(), n)
	}
	before := st.Track(state.DomainMessages)
	h.during = func() {
		if !hist.Notice().Busy || st.Track(state.DomainMessages) == before {
			t.Error("the button doesn't show that the chat is tried again")
		}
	}
	for range 5 {
		hist.Ensure()
	}
	if h.asked != 3 {
		t.Errorf("tried %d times, want 3", h.asked)
	}
	h.answers = []answer{{res: page(false, "hello")}}
	h.during = func() {
		if !hist.Notice().Busy {
			t.Error("the button isn't busy while messages load")
		}
		hist.TryAgain()
	}
	hist.TryAgain()
	wantShown(t, st, "hello")
	if h.asked != 4 || hist.Notice() != (Notice{}) {
		t.Errorf("after Try again: asked %d times, want 4; notice %+v", h.asked, hist.Notice())
	}
}

func TestFailedLoadWaits(t *testing.T) {
	h := &hub{answers: []answer{{err: errors.New("no")}}}
	_, hist := newChat(t, h)
	var pauses []time.Duration
	hist.view = newView(func(d time.Duration, _ func()) func() {
		pauses = append(pauses, d)
		return func() {}
	})
	hist.Ensure()
	hist.Ensure()
	if h.asked != 1 || len(pauses) != 1 || pauses[0] != RetryPause {
		t.Errorf("asked %d times, pauses %v", h.asked, pauses)
	}
}

// A hub that can't reach the machine answers with its copy.
func TestAnswerIsACopy(t *testing.T) {
	for _, c := range []struct {
		texts []string
		title string
	}{{[]string{"hello"}, "Showing saved messages"}, {nil, "The messages couldn't be loaded"}} {
		h := &hub{answers: []answer{{res: page(true, c.texts...)}, {res: page(false, "hello", "new")}}}
		st, hist := newChat(t, h)
		hist.Ensure()
		wantShown(t, st, c.texts...)
		if n := hist.Notice(); n.Title != c.title || n.Detail != "Box can't be reached right now." || n.Action != "Try again" {
			t.Errorf("%+v", n)
		}
		hist.TryAgain()
		wantShown(t, st, "hello", "new")
		if n := hist.Notice(); n != (Notice{}) {
			t.Errorf("after Try again: %+v", n)
		}
	}
}

// An empty copy says nothing about the chat, so it takes no messages away.
func TestEmptyCopyTakesNothingAway(t *testing.T) {
	h := &hub{answers: []answer{{res: page(false, "hello")}, {res: page(true)}}}
	st, hist := newChat(t, h)
	hist.Ensure()
	hist.Reload()
	wantShown(t, st, "hello")
}

// The app's own copy says nothing about the machine.
func TestAnswerIsTheAppsCopy(t *testing.T) {
	for title, texts := range map[string][]string{"Showing saved messages": {"hello"}, "The messages couldn't be loaded": nil} {
		res := page(true, texts...)
		res.OwnCopy = true
		_, hist := newChat(t, &hub{answers: []answer{{res: res}}})
		hist.Ensure()
		if n := hist.Notice(); n.Title != title || strings.Contains(n.Detail, "Box") || n.Action != "Try again" {
			t.Errorf("%+v", n)
		}
	}
}

// The hub's copy may come after the machine woke and gave more.
func TestOldCopyDoesNotWin(t *testing.T) {
	h := &hub{copy: page(true, "saved"), answers: []answer{{res: page(false, "saved", "new")}}}
	st, hist := newChat(t, h)
	setBox(st, "stopped", protocol.HostStatusStopped, "")
	h.whileCopying = func() {
		setBox(st, "running", protocol.HostStatusOnline, "")
		hist.Ensure()
		setBox(st, "stopped", protocol.HostStatusStopped, "")
		h.copy = page(true, "saved", "new")
		hist.Reload()
	}
	hist.Ensure()
	wantShown(t, st, "saved", "new")
}

// While the machine sleeps only the hub's copy is read. Once it is awake the
// machine is asked.
func TestSleepingMachine(t *testing.T) {
	h := &hub{copy: page(true, "saved"), answers: []answer{{res: page(false, "saved", "new")}}}
	st, hist := newChat(t, h)
	setBox(st, "stopped", protocol.HostStatusStopped, "")
	if n := hist.Notice(); n.Title != "Sleeping" || n.Action != "Wake machine" || n.HostID != "box" {
		t.Errorf("without messages: %+v", n)
	}
	hist.Ensure()
	hist.Ensure()
	wantShown(t, st, "saved")
	if n := hist.Notice(); h.asked != 0 || h.copies != 1 || n.Title != "Asleep, showing saved messages" || n.Detail != "" || n.Action != "Wake machine" {
		t.Errorf("machine asked %d times, copy read %d times, %+v", h.asked, h.copies, n)
	}
	setBox(st, "stopped", protocol.HostStatusError, "out of credits")
	if n := hist.Notice(); n.Title != "Wake failed" || n.Detail != "out of credits" || n.Action != "Wake machine" {
		t.Errorf("after a failed wake: %+v", n)
	}
	setBox(st, "running", protocol.HostStatusOnline, "")
	hist.Ensure()
	wantShown(t, st, "saved", "new")
	if n := hist.Notice(); n != (Notice{}) {
		t.Errorf("awake: %+v", n)
	}
}

// Only an empty chat says that the hub is away: over messages the notice would
// flash whenever the app connects.
func TestWithoutTheHub(t *testing.T) {
	h := &hub{answers: []answer{{res: page(false, "hello")}}}
	st, hist := newChat(t, h)
	st.Connection = state.ConnDisconnected
	hist.Ensure()
	if n := hist.Notice(); hist.Loading() || n.Detail != "The app isn't connected to the hub." {
		t.Errorf("empty: loading %v, %+v", hist.Loading(), n)
	}
	st.Connection = state.ConnConnected
	hist.Ensure()
	st.Connection = state.ConnDisconnected
	if n := hist.Notice(); n != (Notice{}) {
		t.Errorf("over messages: %+v", n)
	}
	st.Connection = state.ConnConnected
	h.answers = []answer{{err: state.ErrBackendUnavailable}}
	hist.Reload()
	if n := hist.Notice(); n.Title != "Newer messages couldn't be loaded" || n.Action != "Try again" {
		t.Errorf("over messages, while the app says it is connected: %+v", n)
	}
	st.Connection = state.ConnDisconnected
	hist.Ensure()
	if n := hist.Notice(); n != (Notice{}) {
		t.Errorf("once the app knows: %+v", n)
	}
	h.during = func() {
		if n := hist.Notice(); n != (Notice{}) {
			t.Errorf("while it loads again: %+v", n)
		}
	}
	h.answers = []answer{{res: page(false, "hello")}}
	st.Connection = state.ConnConnected
	hist.Ensure()
	if n := hist.Notice(); n != (Notice{}) {
		t.Errorf("connected again: %+v", n)
	}
}

func TestErrorText(t *testing.T) {
	for want, err := range map[string]error{
		"The app isn't connected to the hub.":     state.ErrBackendUnavailable,
		"The app lost its connection to the hub.": fmt.Errorf("%w: read tcp: reset by peer", client.ErrConnectionLost),
		"The hub didn't answer in time.":          fmt.Errorf("call: %w", context.DeadlineExceeded),
		"no such thread":                          errors.New("no such thread"),
		"The disk is full.":                       &protocol.RPCError{Code: "internal", Message: "The disk is full."},
	} {
		if got := errorText(err); got != want {
			t.Errorf("%v: %q, want %q", err, got, want)
		}
	}
}

// Two readers of a chat can end in the wrong order: the refresh after an event
// shows a reply before the page that was read as the chat opened arrives.
func TestOlderPageDoesNotWin(t *testing.T) {
	older, newer := page(false, "a"), page(false, "a", "b")
	older.HighSeq, newer.HighSeq = 7, 8
	h := &hub{answers: []answer{{res: older}}}
	st, hist := newChat(t, h)
	h.during = func() { st.StartMessageReadAsync(tid).Apply(newer) }
	hist.Ensure()
	hist.Ensure()
	wantShown(t, st, "a", "b")
	if h.asked != 1 || !hist.Loaded() {
		t.Errorf("asked %d times, loaded %v; want once", h.asked, hist.Loaded())
	}
}

// An answer that says "nothing new" shows nothing, so it must not keep away a
// page that waits to show.
func TestNothingNewKeepsNoPageAway(t *testing.T) {
	first, waiting := page(false, "a"), page(false, "a", "b")
	first.HighSeq, waiting.HighSeq = 7, 8
	h := &hub{answers: []answer{{res: first}, {res: protocol.MessageListResult{HighSeq: 9, Unchanged: true}}}}
	st, hist := newChat(t, h)
	hist.Ensure()
	read := st.StartMessageReadAsync(tid)
	hist.Reload()
	read.Apply(waiting)
	wantShown(t, st, "a", "b")
}

// The thread moves while its messages load. What the machine before says is
// dropped, and the new one is asked.
func TestPageOfTheMachineBeforeIsDropped(t *testing.T) {
	old, now := page(false, "old"), page(false, "a", "b")
	old.HighSeq, now.HighSeq = 90, 5
	h := &hub{answers: []answer{{res: old}, {res: now}}}
	st, hist := newChat(t, h)
	h.during = func() {
		st.UpsertThread(protocol.Thread{ID: tid, HostID: "other box", Status: protocol.ThreadStatusIdle})
	}
	hist.Ensure()
	wantShown(t, st)
	if hist.Loaded() {
		t.Error("the chat counts as loaded")
	}
	hist.Ensure()
	wantShown(t, st, "a", "b")
}

// The event stream starts again while the hub's copy of a sleeping chat loads.
// That copy, or the error that comes instead, is dropped, and doesn't count as
// the one read.
func TestObsoleteCopyIsReadAgain(t *testing.T) {
	for name, err := range map[string]error{"copy": nil, "error": errors.New("no answer")} {
		t.Run(name, func(t *testing.T) {
			h := &hub{copy: page(true, "old"), copyErr: err}
			st, hist := newChat(t, h)
			setBox(st, "stopped", protocol.HostStatusStopped, "")
			var reload func()
			hist.view = newView(func(_ time.Duration, fn func()) func() { reload = fn; return func() {} })
			h.whileCopying = func() {
				st.NoteEventStreamStarted()
				hist.Ensure() // sees the change while the copy still loads
				h.copy = page(true, "old", "new")
			}
			hist.Ensure()
			reload()
			wantShown(t, st, "old", "new")
			if h.copies != 2 {
				t.Errorf("read the hub's copy %d times, want 2", h.copies)
			}
		})
	}
}

// A thread that is back is read again, also one whose machine isn't known, and
// before the first event.
func TestRestoredThreadIsReadAgain(t *testing.T) {
	st, hist := newChat(t, &hub{answers: []answer{{res: page(false, "a")}, {res: page(false, "a", "b")}}})
	th := protocol.Thread{ID: tid, Status: protocol.ThreadStatusIdle}
	st.UpsertThread(th)
	hist.Ensure()
	if missedOf(st, tid) != (missed{}) {
		t.Fatal("the thread has something to compare")
	}
	st.RemoveThread(tid)
	hist.Ensure()
	st.ShowThreads([]protocol.Thread{th})
	hist.Ensure()
	wantShown(t, st, "a", "b")
}

// A thread is deleted while its messages load. Whatever comes of that, nothing
// shows, and nothing more loads until the thread is back.
func TestRemovedWhileLoading(t *testing.T) {
	failed := errors.New("no such thread")
	for name, c := range map[string]struct {
		asleep bool
		err    error
	}{"page": {}, "error": {err: failed}, "copy": {asleep: true}, "error for a copy": {true, failed}} {
		t.Run(name, func(t *testing.T) {
			h := &hub{answers: []answer{{page(false, "a"), c.err}, {res: page(false, "a", "b")}}, copy: page(true, "a"), copyErr: c.err}
			st, hist := newChat(t, h)
			if c.asleep {
				setBox(st, "stopped", protocol.HostStatusStopped, "")
			}
			visuals := 0
			hist.OnLoaded = func() { visuals++ }
			remove := func() { st.RemoveThread(tid) }
			h.during, h.whileCopying = remove, remove
			hist.Ensure()
			if hist.Loading() || hist.failures != 0 || hist.failed != "" {
				t.Errorf("after the read: loading %v, %d failures, %q", hist.Loading(), hist.failures, hist.failed)
			}
			hist.Ensure()
			hist.Reload()
			wantShown(t, st)
			if h.asked+h.copies != 1 || visuals != 0 || hist.Loading() || hist.Notice() != (Notice{}) {
				t.Errorf("asked %d times, loaded visuals %d times, loading %v, notice %+v", h.asked+h.copies, visuals, hist.Loading(), hist.Notice())
			}
			setBox(st, "running", protocol.HostStatusOnline, "")
			st.ShowThreads([]protocol.Thread{{ID: tid, HostID: "box", Status: protocol.ThreadStatusIdle}})
			h.answers, h.during = []answer{{res: page(false, "a", "b")}}, nil
			hist.Ensure()
			wantShown(t, st, "a", "b")
		})
	}
}
