package thread_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
	"glitched-nova/internal/ui/theme"
	"glitched-nova/internal/ui/thread"
)

// pagedBackend has a long conversation and an output of any length.
type pagedBackend struct {
	state.BaseBackend
	msgs     []protocol.Message
	items    []protocol.TurnItem
	before   func() // happens while a page before a message is read
	fail     error
	failOnly string // fail only pages before a message, "older"
	output   string
	stopErr  error
}

func (b *pagedBackend) ListMessages(_ context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	if b.fail != nil && (b.failOnly == "" || p.BeforeID != "") {
		return protocol.MessageListResult{}, b.fail
	}
	if b.before != nil && p.BeforeID != "" {
		defer b.before()
	}
	end := len(b.msgs)
	for i, m := range b.msgs {
		if m.ID == p.BeforeID {
			end = i
		}
	}
	from := max(0, end-4)
	return protocol.MessageListResult{Messages: b.msgs[from:end], TurnItems: b.items, HasMore: from > 0}, nil
}

func (b *pagedBackend) StopThread(context.Context, protocol.ThreadStopParams) error { return b.stopErr }

func (b *pagedBackend) Call(_ context.Context, method string, params, result any) error {
	if method != protocol.MethodThreadReadToolOutput {
		return state.ErrBackendUnavailable
	}
	if b.fail != nil {
		return b.fail
	}
	from := int(params.(protocol.ThreadReadToolOutputParams).Offset)
	to := min(len(b.output), from+64<<10)
	*result.(*protocol.ThreadReadToolOutputResult) = protocol.ThreadReadToolOutputResult{Content: b.output[from:to], NextOffset: int64(to), EOF: to == len(b.output)}
	return nil
}

func newHistoryChat(t *testing.T, b *pagedBackend) (*state.AppState, func() *ui.Tester) {
	t.Helper()
	if b.msgs == nil {
		b.msgs = tocTestMessages("t", time.Now().Add(-time.Hour), 0, 20)
	}
	st := state.NewAppState(b)
	st.Sound.SetMuted(true)
	st.Connection = state.ConnConnected
	st.Threads = []protocol.Thread{{ID: "t", Title: "Long", Status: protocol.ThreadStatusIdle}}
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "t"})
	return st, func() *ui.Tester {
		tt := ui.NewTester(func() {
			theme.ApplyTheme(false, style.Color{})
			thread.ChatView(st, "t")
		}, 500, 3000)
		t.Cleanup(tt.Close)
		tt.Frame()
		return tt
	}
}

func TestEarlierMessagesFromTheTopOfTheChat(t *testing.T) {
	b := &pagedBackend{}
	st, open := newHistoryChat(t, b)
	tt := open()
	const more = "Load earlier messages into the conversation"
	if err := tt.Click(more); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if n := len(st.ActiveMessages["t"]); n != 8 {
		t.Fatalf("%d messages after one page more", n)
	}
	b.fail, b.failOnly = errors.New("host is away"), "older"
	if err := tt.Click(more); err != nil {
		t.Fatal(err)
	}
	if len(st.Toasts) == 0 || !strings.Contains(st.Toasts[len(st.Toasts)-1].Body, "host is away") {
		t.Fatal("a failed page says nothing")
	}
}

func TestLinkToAnOlderMessage(t *testing.T) {
	b := &pagedBackend{}
	st, open := newHistoryChat(t, b)
	st.OpenOrFocusThreadMessage("t", "m02")
	tt := open()
	for range 20 {
		tt.Frame()
	}
	if st.PendingMessageJumpFor("t") != "" || len(st.ActiveMessages["t"]) < 18 {
		t.Fatalf("%d messages loaded, still waiting for %q", len(st.ActiveMessages["t"]), st.PendingMessageJumpFor("t"))
	}
	st.OpenOrFocusThreadMessage("t", "gone")
	for range 20 {
		tt.Frame()
	}
	if st.PendingMessageJumpFor("t") != "" || st.Toasts[len(st.Toasts)-1].Title != "Message not found" {
		t.Fatalf("a message that is gone is still waited for: %+v", st.Toasts)
	}
}

// The user may go to the end of the chat before the message of a link is there.
func TestJumpToLatestLeavesTheMessageOfALink(t *testing.T) {
	st, open := newHistoryChat(t, &pagedBackend{msgs: tocTestMessages("t", time.Now().Add(-time.Hour), 0, 120)})
	st.OpenOrFocusThreadMessage("t", "m40")
	tt := open()
	for range 60 {
		tt.Frame()
	}
	st.Connection = state.ConnReconnecting
	for range 20 {
		tt.Frame()
	}
	st.OpenOrFocusThreadMessage("t", "m02")
	for range 5 {
		tt.Frame()
	}
	if st.PendingMessageJumpFor("t") != "m02" {
		t.Fatalf("looks for %q", st.PendingMessageJumpFor("t"))
	}
	if err := tt.Click("Jump to latest"); err != nil {
		t.Fatal(err)
	}
	if id := st.PendingMessageJumpFor("t"); id != "" {
		t.Errorf("still looks for %q", id)
	}
}

func TestMessagesThatCannotBeLoadedSayWhy(t *testing.T) {
	defer thread.SetHistoryRetryPauseForTest(0)()
	b := &pagedBackend{fail: errors.New("the host doesn't answer")}
	st, open := newHistoryChat(t, b)
	tt := open()
	for range 3 {
		st.Touch(state.DomainData)
		tt.Frame()
	}
	if !tt.HasText("The messages couldn't be loaded") || !tt.HasText("the host doesn't answer") {
		t.Fatalf("texts %q", tt.Texts())
	}
	b.fail = nil
	if err := tt.Click("Try Again"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if len(st.ActiveMessages["t"]) != 4 {
		t.Fatal("trying again loads nothing")
	}
}

func TestFullOutputIsFull(t *testing.T) {
	var lines strings.Builder
	for i := 1; i <= 50000; i++ {
		fmt.Fprintln(&lines, i)
	}
	b := &pagedBackend{output: lines.String()}
	for _, output := range []string{lines.String(), lines.String()[:100<<10], "short\n"} {
		b.output = output
		got, err := thread.ReadFullToolOutputForTest(b, "t", "i")
		if err != nil {
			t.Fatal(err)
		}
		if len(output) <= 128<<10 && got != output {
			t.Errorf("%d bytes came as %d", len(output), len(got))
		}
		if !strings.HasPrefix(got, output[:5]) || !strings.HasSuffix(got, output[len(output)-5:]) || len(got) > 130<<10 {
			t.Errorf("of %d bytes came %d, from %q to %q", len(output), len(got), got[:5], got[len(got)-5:])
		}
	}
}

func TestStopThatFailsIsTakenBack(t *testing.T) {
	b := &pagedBackend{stopErr: errors.New("hub refuses")}
	st, open := newHistoryChat(t, b)
	st.Threads[0].Status, st.Threads[0].ActiveRunID = protocol.ThreadStatusWorking, "r"
	tt := open()
	if err := tt.Click("Stop"); err != nil {
		t.Fatal(err)
	}
	if th, _ := st.FindThread("t"); th.Status != protocol.ThreadStatusWorking || th.ActiveRunID != "r" || len(st.Toasts) == 0 {
		t.Fatalf("a thread that works on looks %s, %d notices", th.Status, len(st.Toasts))
	}
}

// slowFirstBackend answers its first message list only once released, with
// what it had when asked.
type slowFirstBackend struct {
	state.BaseBackend
	msgs    []protocol.Message
	calls   atomic.Int32
	asked   chan context.Context // the first load's
	release chan struct{}
}

func (b *slowFirstBackend) ListMessages(ctx context.Context, _ protocol.MessageListParams) (protocol.MessageListResult, error) {
	res := protocol.MessageListResult{Messages: b.msgs}
	if b.calls.Add(1) == 1 {
		b.asked <- ctx
		<-b.release
	}
	return res, nil
}

// Leaving a chat while it loads and coming back loads it again. The first
// load, which ends last, doesn't take newer messages away.
func TestOldLoadDoesNotOverwriteNewerMessages(t *testing.T) {
	all := tocTestMessages("t", time.Now().Add(-time.Hour), 0, 3)
	b := &slowFirstBackend{msgs: all[:2], asked: make(chan context.Context, 1), release: make(chan struct{})}
	st := state.NewAppState(b)
	st.Sound.SetMuted(true)
	st.Connection = state.ConnConnected
	st.Threads = []protocol.Thread{{ID: "t", Title: "Chat", Status: protocol.ThreadStatusIdle}}
	st.AttachWindow(&mygo.Window{}) // load in the background
	open := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		theme.ApplyTheme(false, style.Color{})
		ui.Show(open.Get, func() { thread.ChatView(st, "t") })
	}, 500, 3000)
	t.Cleanup(tt.Close)
	tt.Frame()
	var load context.Context
	select {
	case load = <-b.asked:
	case <-time.After(10 * time.Second):
		t.Fatal("the chat did not load")
	}

	st.AttachWindow(nil) // from here on, results apply at once
	open.Set(false)
	tt.Frame()
	b.msgs = all
	open.Set(true)
	tt.Frame()
	if n := len(st.ActiveMessages["t"]); n != 3 {
		t.Fatalf("%d messages after coming back, want 3", n)
	}
	open.Set(false) // the old load is handled on another goroutine, so nothing may draw
	tt.Frame()
	close(b.release)
	<-load.Done() // canceled once the result is handled
	if !errors.Is(load.Err(), context.Canceled) {
		t.Fatalf("the old load ended with %v", load.Err())
	}
	if n := len(st.ActiveMessages["t"]); n != 3 {
		t.Fatalf("the old load left %d messages, want 3", n)
	}
}

// A chat opens with what the app has from before, and then gets the latest
// page. Calls from in between must not stay below the newest message, and
// earlier messages load from the page on, without a gap.
func TestChatOpenedAfterManyMessages(t *testing.T) {
	b := &pagedBackend{msgs: tocTestMessages("t", time.Now().Add(-time.Hour), 0, 20)}
	st, open := newHistoryChat(t, b)
	var calls []protocol.TurnItem
	for _, m := range b.msgs[5:12] {
		calls = append(calls, protocol.TurnItem{ID: "call-" + m.ID, ThreadID: "t", MessageID: m.ID, Kind: protocol.TurnItemCommand, Phase: protocol.TurnPhaseDone, Title: "Step", CreatedAt: m.CreatedAt})
	}
	st.ActiveTurnItems["t"] = calls
	st.ActiveMessages["t"] = slices.Clone(b.msgs[:4])
	b.items = calls
	tt := open()
	tt.Frame()
	if got := st.ActiveMessages["t"]; len(got) != 4 || got[0].ID != b.msgs[16].ID {
		t.Errorf("%d messages, want only the latest page", len(got))
	}
	if tt.HasText("tool actions") {
		t.Errorf("calls of messages that aren't here: %q", tt.Texts())
	}
	const more = "Load earlier messages into the conversation"
	for range 4 {
		if err := tt.Click(more); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}
	if got := st.ActiveMessages["t"]; !slices.EqualFunc(got, b.msgs, func(a, b protocol.Message) bool { return a.ID == b.ID }) {
		t.Errorf("%d messages after loading all, want %d in order", len(got), len(b.msgs))
	}
	if tt.Click(more) == nil {
		t.Error("there is still more to load")
	}
}

// Earlier messages that arrive after the chat has caught up don't join it.
func TestEarlierMessagesThatComeTooLate(t *testing.T) {
	b := &pagedBackend{msgs: tocTestMessages("t", time.Now().Add(-time.Hour), 0, 30)}
	all := b.msgs
	b.msgs = all[:12]
	st, open := newHistoryChat(t, b)
	tt := open()
	b.before = func() {
		b.before, b.msgs = nil, all
		st.ApplyMessageList("t", protocol.MessageListResult{Messages: slices.Clone(all[26:]), HasMore: true})
	}
	if err := tt.Click("Load earlier messages into the conversation"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if got := st.ActiveMessages["t"]; len(got) != 4 || got[0].ID != all[26].ID {
		t.Errorf("%d messages from %s, want only the latest page", len(got), got[0].ID)
	}
	if !st.HasEarlierMessages("t") {
		t.Error("nothing says that there are earlier messages")
	}
}

// sleepingBackend is a chat whose machine sleeps. The hub's copy has its first
// messages and the latest page, and knows that some are missing in between.
type sleepingBackend struct {
	pagedBackend
	copied int // how many of the first messages the copy has
	latest protocol.MessageListResult
}

func (b *sleepingBackend) LoadCachedMessages(protocol.MessageListParams) (protocol.MessageListResult, bool) {
	return protocol.MessageListResult{}, false
}

func (b *sleepingBackend) FetchHubCachedMessages(_ context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	switch p.BeforeID {
	case "":
		b.latest, _ = b.pagedBackend.ListMessages(context.Background(), p)
		res := b.latest
		res.Cached = true
		return res, nil
	case b.latest.Messages[0].ID:
		return protocol.MessageListResult{Messages: b.msgs[:b.copied], Cached: true}, nil
	}
	return protocol.MessageListResult{Cached: true}, nil
}

// The machine has nothing newer than the copy, so its latest page is the one
// that the app has.
func (b *sleepingBackend) ListMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	res, err := b.pagedBackend.ListMessages(ctx, p)
	res.Unchanged = p.BeforeID == ""
	return res, err
}

func TestMessagesMissingWhileTheMachineSleptLoadOnceItWakes(t *testing.T) {
	b := &sleepingBackend{copied: 3}
	b.msgs = tocTestMessages("t", time.Now().Add(-time.Hour), 0, 15)
	h := protocol.Host{ID: "box", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusStopped,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "box", SandboxState: "stopped"}}
	st := state.NewAppState(b)
	st.Sound.SetMuted(true)
	st.Connection = state.ConnConnected
	st.UpsertHost(h)
	st.UpsertThread(protocol.Thread{ID: "t", HostID: h.ID, Status: protocol.ThreadStatusIdle})
	st.Navigate(state.Route{Kind: state.RouteThread, ID: "t"})
	tt := ui.NewTester(func() {
		theme.ApplyTheme(false, style.Color{})
		thread.ChatView(st, "t")
	}, 500, 3000)
	defer tt.Close()
	tt.Frame()
	tt.Frame()
	const more = "Load earlier messages into the conversation"
	if err := tt.Click(more); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if n := len(st.ActiveMessages["t"]); n != 7 {
		t.Fatalf("%d messages while the machine sleeps, want the 7 of the copy", n)
	}

	awake := h
	awake.Status, awake.Sandbox = protocol.HostStatusOnline, &protocol.HostSandboxMeta{ProviderID: h.Sandbox.ProviderID, SandboxID: "box", SandboxState: "running"}
	st.UpsertHost(awake)
	tt.Frame()
	tt.Frame()
	for range 3 {
		if err := tt.Click(more); err != nil {
			t.Fatal(err)
		}
		tt.Frame()
	}
	if got := st.ActiveMessages["t"]; !slices.EqualFunc(got, b.msgs, func(a, b protocol.Message) bool { return a.ID == b.ID }) {
		t.Errorf("%d messages once it is awake, want all %d in order", len(got), len(b.msgs))
	}
}

// copyBackend answers as a hub that can't reach the thread's machine.
type copyBackend struct {
	*pagedBackend
	reached bool
}

func (b *copyBackend) ListMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	res, err := b.pagedBackend.ListMessages(ctx, p)
	res.Cached = !b.reached
	return res, err
}

func TestSavedMessagesSaySo(t *testing.T) {
	b := &copyBackend{pagedBackend: &pagedBackend{}}
	st, open := newHistoryChat(t, b.pagedBackend)
	st.Backend = b
	tt := open()
	tt.Frame()
	if len(st.ActiveMessages["t"]) == 0 || !tt.HasText("Showing saved messages") {
		t.Fatalf("texts %q", tt.Texts())
	}
	b.reached = true
	if err := tt.Click("Try Again"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if tt.HasText("Showing saved messages") {
		t.Fatal("the notice stays once the machine answers")
	}
}
