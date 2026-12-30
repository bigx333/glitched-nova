package mobile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	"glitched-nova/internal/protocol"
	"glitched-nova/internal/ui/state"
)

// longChatBackend is a long chat that is read in pages of 12. While its machine
// sleeps, the hub's copy has the latest page and the first messages only.
type longChatBackend struct {
	*mockMobileBackend
	msgs   []protocol.Message
	reads  int // of earlier messages
	fail   error
	during func() // happens while earlier messages are read
	copied int
	// copyFail is what reading the hub's copy ends with.
	copyFail error
	own      []protocol.Message   // earlier ones in the app's own copy
	asked    chan context.Context // set to hold a read of earlier messages until release
	release  chan struct{}
	away     bool // the hub answers with its copy, as it can't reach the machine
}

func newLongChat(n int) *longChatBackend {
	b := &longChatBackend{mockMobileBackend: &mockMobileBackend{}}
	at := time.Now().Add(-5 * time.Hour)
	for k := range n {
		b.msgs = append(b.msgs, protocol.Message{ID: fmt.Sprintf("long-%02d", k), ThreadID: toolsThread, RunID: fmt.Sprint(k), Role: protocol.RoleAssistant, Status: "complete", Text: longText(k) + strings.Repeat("\n\nMore of it", 4), CreatedAt: at.Add(time.Duration(k) * time.Minute)})
	}
	return b
}

func longText(k int) string { return fmt.Sprintf("Message %02d", k) }

func (b *longChatBackend) ListMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	end := len(b.msgs)
	if p.BeforeID != "" {
		b.reads++
		if b.during != nil {
			b.during()
		}
		if b.asked != nil {
			b.asked <- ctx
			<-b.release
		}
		if b.away {
			return protocol.MessageListResult{Messages: b.msgs[:b.copied], Cached: true}, nil
		}
		if b.fail != nil {
			return protocol.MessageListResult{}, b.fail
		}
		end = slices.IndexFunc(b.msgs, func(m protocol.Message) bool { return m.ID == p.BeforeID })
	}
	from := max(0, end-12)
	return protocol.MessageListResult{Messages: slices.Clone(b.msgs[from:end]), HasMore: from > 0, Unchanged: p.BeforeID == "" && b.copied > 0}, nil
}

func (b *longChatBackend) LoadCachedMessages(p protocol.MessageListParams) (protocol.MessageListResult, bool) {
	if p.BeforeID != "" && len(b.own) > 0 {
		return protocol.MessageListResult{Messages: b.own, Cached: true, OwnCopy: true}, true
	}
	return protocol.MessageListResult{}, false
}

func (b *longChatBackend) FetchHubCachedMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	if p.BeforeID != "" && b.asked != nil {
		b.asked <- ctx
		<-b.release
	}
	res := protocol.MessageListResult{Messages: b.msgs[:b.copied]}
	if b.copyFail != nil {
		return protocol.MessageListResult{}, b.copyFail
	}
	if p.BeforeID == "" {
		res, _ = b.ListMessages(ctx, p)
		res.Unchanged = false
	}
	res.Cached = true
	return res, nil
}

// openLongChat opens the chat of b, which is at its end then.
func openLongChat(t *testing.T, b *longChatBackend, host *protocol.Host) (*state.AppState, *ui.Tester) {
	t.Helper()
	st, sh, tt := toolsChat(t, 390, 0, false)
	st.Backend = b
	if host != nil {
		changeChat(st, tt, func() {
			st.UpsertHost(*host)
			th, _ := chatThread(st, toolsThread)
			onHost := *th
			onHost.HostID = host.ID
			st.UpsertThread(onHost)
		})
		sh.history(st, toolsThread).Reload()
	} else {
		sh.history(st, toolsThread).Reload()
	}
	settle(tt)
	return st, tt
}

func settle(tt *ui.Tester) {
	for range 4 {
		tt.Frame()
	}
}

func toTop(tt *ui.Tester) { tt.Scroll(ui.Point{X: 195, Y: 400}, 0, -5000) }

func TestPhoneLoadsEarlierMessagesAtTheTop(t *testing.T) {
	b := newLongChat(40)
	st, tt := openLongChat(t, b, nil)
	if !tt.HasText(longText(39)) || b.reads != 0 {
		t.Fatalf("the chat opens with %d reads of earlier messages: %q", b.reads, tt.Texts())
	}

	oldest := longText(28)
	var before ui.Rect
	b.during = func() { before, _ = tt.Find(oldest) }
	toTop(tt)
	settle(tt)
	if b.reads != 1 || len(st.MessagesFor(toolsThread)) != 24 {
		t.Fatalf("%d reads, %d messages at the top, want one page more", b.reads, len(st.MessagesFor(toolsThread)))
	}
	if after, ok := tt.Find(oldest); !ok || after.Y != before.Y {
		t.Errorf("the message at the top went from %v to %v (shown: %v)", before.Y, after.Y, ok)
	}

	for range 4 {
		toTop(tt)
		settle(tt)
	}
	if got := st.MessagesFor(toolsThread); len(got) != 40 || b.reads != 3 {
		t.Errorf("%d messages after %d reads, want all 40 after 3", len(got), b.reads)
	}
	if !tt.HasText(longText(0)) || tt.HasText("Loading earlier messages…") {
		t.Errorf("want the first message, and nothing that loads: %q", tt.Texts())
	}
}

func TestPhoneSaysWhyEarlierMessagesDontLoad(t *testing.T) {
	b := newLongChat(20)
	b.fail = errors.New("host is away")
	st, tt := openLongChat(t, b, nil)
	toTop(tt)
	settle(tt)
	if !tt.HasText("host is away") || b.reads != 1 {
		t.Fatalf("after %d reads, want the reason once: %q", b.reads, tt.Texts())
	}
	tt.Scroll(ui.Point{X: 195, Y: 400}, 0, 5000)
	settle(tt)
	if tt.HasText("host is away") {
		t.Error("the reason covers the end of the chat")
	}
	toTop(tt)
	settle(tt)
	if !tt.HasText("host is away") || b.reads != 1 {
		t.Errorf("back at the top after %d reads: %q", b.reads, tt.Texts())
	}
	b.fail = nil
	if err := tt.Click("Try again"); err != nil {
		t.Fatal(err)
	}
	settle(tt)
	if n := len(st.MessagesFor(toolsThread)); n != 20 || tt.HasText("host is away") {
		t.Errorf("%d messages after trying again: %q", n, tt.Texts())
	}

	changeChat(st, tt, func() {
		st.ApplyMessageList(toolsThread, protocol.MessageListResult{Messages: slices.Clone(b.msgs[16:]), TurnItems: nil})
		st.NoteEarlierMessages(toolsThread)
		st.Connection = state.ConnDisconnected
		st.Touch(state.DomainConnection)
	})
	toTop(tt)
	settle(tt)
	if !tt.HasText(state.ErrOlderMessagesOffline.Error()) {
		t.Errorf("offline: %q", tt.Texts())
	}
	changeChat(st, tt, func() {
		st.Connection = state.ConnConnected
		st.Touch(state.DomainConnection)
	})
	settle(tt)
	if n := len(st.MessagesFor(toolsThread)); n != 12 || tt.HasText(state.ErrOlderMessagesOffline.Error()) {
		t.Errorf("%d messages once connected again, want the latest 12: %q", n, tt.Texts())
	}
	toTop(tt)
	settle(tt)
	if n := len(st.MessagesFor(toolsThread)); n != 20 {
		t.Errorf("%d messages at the top, want 20 with a page more", n)
	}
}

// Messages that the hub's copy misses load once the machine is awake, also if
// that has nothing newer.
func TestPhoneFillsTheGapOfACopy(t *testing.T) {
	b := newLongChat(40)
	b.copied = 5
	box := protocol.Host{ID: "box", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusStopped,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "box", SandboxState: "stopped"}}
	st, tt := openLongChat(t, b, &box)
	toTop(tt)
	settle(tt)
	if n := len(st.MessagesFor(toolsThread)); n != 17 {
		t.Fatalf("%d messages while the machine sleeps, want the 17 of the copy", n)
	}
	changeChat(st, tt, func() {
		box.Status, box.Sandbox = protocol.HostStatusOnline, &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "box", SandboxState: "running"}
		st.UpsertHost(box)
	})
	for range 5 {
		toTop(tt)
		settle(tt)
	}
	if got := st.MessagesFor(toolsThread); !slices.EqualFunc(got, b.msgs, func(a, b protocol.Message) bool { return a.ID == b.ID }) {
		t.Errorf("%d messages once it is awake, want all 40 in order", len(got))
	}
}

// A copy that ends before the chat does says so, and the rest loads once the
// machine is awake.
func TestPhoneCopyWithoutEarlierMessages(t *testing.T) {
	b := newLongChat(40)
	box := protocol.Host{ID: "box", Kind: protocol.HostKindSandbox, Enabled: true, Status: protocol.HostStatusStopped,
		Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "box", SandboxState: "stopped"}}
	st, tt := openLongChat(t, b, &box)
	toTop(tt)
	settle(tt)
	if !tt.HasText(state.ErrOlderMessagesAsleep.Error()) || !st.HasEarlierMessages(toolsThread) {
		t.Errorf("earlier ones: %v, shown: %q", st.HasEarlierMessages(toolsThread), tt.Texts())
	}
}

// A page of the copy that comes once the machine is back would hide what the
// copy misses.
func TestPhoneCopyThatComesTooLate(t *testing.T) {
	box := func(status protocol.HostStatus, sandbox string) *protocol.Host {
		return &protocol.Host{ID: "box", Kind: protocol.HostKindSandbox, Enabled: true, Status: status,
			Sandbox: &protocol.HostSandboxMeta{ProviderID: protocol.SandboxProviderBoat, SandboxID: "box", SandboxState: sandbox}}
	}
	awake := box(protocol.HostStatusOnline, "running")
	for name, tc := range map[string]struct {
		host *protocol.Host // as the read begins
		back func(st *state.AppState)
	}{
		"machine wakes":            {box(protocol.HostStatusStopped, "stopped"), func(st *state.AppState) { st.UpsertHost(*awake) }},
		"machine was away shortly": {awake, func(st *state.AppState) { st.NoteEventStreamStarted() }},
	} {
		t.Run(name, func(t *testing.T) {
			b := newLongChat(40)
			b.copied = 5
			st, tt := openLongChat(t, b, tc.host)
			b.asked, b.release = make(chan context.Context, 1), make(chan struct{})
			b.away = tc.host == awake
			st.AttachWindow(&mygo.Window{}) // load in the background
			toTop(tt)
			var load context.Context
			select {
			case load = <-b.asked:
			case <-time.After(10 * time.Second):
				t.Fatal("nothing loads")
			}
			st.AttachWindow(nil) // from here on, results apply at once
			changeChat(st, tt, func() { tc.back(st) })
			close(b.release)
			<-load.Done() // canceled once the result is handled
			b.asked, b.away = nil, false
			settle(tt)
			if got := st.MessagesFor(toolsThread); len(got) != 24 || got[0].ID != b.msgs[16].ID {
				t.Errorf("%d messages from %s, want the machine's page before the latest one", len(got), got[0].ID)
			}
		})
	}
}

func TestPhoneEarlierMessagesInTheBackground(t *testing.T) {
	b := newLongChat(40)
	st, tt := openLongChat(t, b, nil)
	b.asked, b.release = make(chan context.Context, 1), make(chan struct{})
	b.fail = errors.New("connection lost")
	st.AttachWindow(&mygo.Window{}) // load in the background
	toTop(tt)
	var load context.Context
	select {
	case load = <-b.asked:
	case <-time.After(10 * time.Second):
		t.Fatal("nothing loads")
	}
	settle(tt)
	if !tt.HasText("Loading earlier messages…") {
		t.Errorf("nothing says that messages load: %q", tt.Texts())
	}

	// The connection comes back before the read from before that fails.
	st.AttachWindow(nil) // from here on, results apply at once
	for _, conn := range []state.ConnectionStatus{state.ConnDisconnected, state.ConnConnected} {
		st.Connection = conn
		st.Touch(state.DomainConnection)
		tt.Frame()
	}
	close(b.release)
	<-load.Done() // canceled once the result is handled
	b.asked, b.fail = nil, nil
	settle(tt)
	if n := len(st.MessagesFor(toolsThread)); n != 24 || tt.HasText("connection lost") {
		t.Errorf("%d messages, want a page more: %q", n, tt.Texts())
	}
}
