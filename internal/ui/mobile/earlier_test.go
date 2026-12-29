package mobile

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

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

func (b *longChatBackend) ListMessages(_ context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	end := len(b.msgs)
	if p.BeforeID != "" {
		b.reads++
		if b.during != nil {
			b.during()
		}
		if b.fail != nil {
			return protocol.MessageListResult{}, b.fail
		}
		end = slices.IndexFunc(b.msgs, func(m protocol.Message) bool { return m.ID == p.BeforeID })
	}
	from := max(0, end-12)
	return protocol.MessageListResult{Messages: slices.Clone(b.msgs[from:end]), HasMore: from > 0, Unchanged: p.BeforeID == "" && b.copied > 0}, nil
}

func (b *longChatBackend) LoadCachedMessages(protocol.MessageListParams) (protocol.MessageListResult, bool) {
	return protocol.MessageListResult{}, false
}

func (b *longChatBackend) FetchHubCachedMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	res := protocol.MessageListResult{Messages: b.msgs[:b.copied]}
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
		delete(sh.MessagesLoaded, toolsThread)
		ensureThreadMessages(st, sh, toolsThread, false)
	} else {
		ensureThreadMessages(st, sh, toolsThread, true)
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
	if n := len(st.MessagesFor(toolsThread)); n != 16 {
		t.Errorf("%d messages once connected again, want 16 with a page more", n)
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
