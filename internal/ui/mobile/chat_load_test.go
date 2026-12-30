package mobile

import (
	"context"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// slowLoadBackend answers a message list with what it had when asked, after
// what meanwhile does.
type slowLoadBackend struct {
	*mockMobileBackend
	meanwhile func()
}

func (b *slowLoadBackend) ListMessages(ctx context.Context, p protocol.MessageListParams) (protocol.MessageListResult, error) {
	res, err := b.mockMobileBackend.ListMessages(ctx, p)
	if f := b.meanwhile; f != nil {
		b.meanwhile = nil
		f()
	}
	return res, err
}

// When the event stream starts again, the open chat loads again. A load from
// before that ends last doesn't take newer messages away.
func TestPhoneOldLoadDoesNotOverwriteNewerMessages(t *testing.T) {
	const tid = "th-1"
	now := time.Now()
	question := protocol.Message{ID: "m1", ThreadID: tid, Role: protocol.RoleUser, Text: "question", CreatedAt: now.Add(-time.Minute)}
	answer := protocol.Message{ID: "m2", ThreadID: tid, Role: protocol.RoleAssistant, Text: "answer", CreatedAt: now}
	be := &mockMobileBackend{messages: map[string][]protocol.Message{tid: {question}}}
	st := seededAppState(be, &mockMobileHubs{})
	slow := &slowLoadBackend{mockMobileBackend: be}
	st.Backend = slow
	sh := NewShell()
	sh.ActiveThreadID, sh.LastThreadID = tid, tid
	tt := newPhoneTester(t, st, sh)

	during := 0
	slow.meanwhile = func() {
		be.messages[tid] = []protocol.Message{question, answer}
		st.NoteEventStreamStarted()
		tt.Frame()
		tt.Advance(time.Second)
		during = len(st.ActiveMessages[tid])
	}
	sh.history(st, tid).Reload()
	if during != 2 {
		t.Fatalf("%d messages after the stream started again, want 2", during)
	}
	if n := len(st.ActiveMessages[tid]); n != 2 {
		t.Fatalf("the old load left %d messages, want 2", n)
	}
	if !sh.history(st, tid).Loaded() {
		t.Fatal("the chat does not count as loaded")
	}
}

// A chat left while it loads may miss messages when the event stream starts
// again meanwhile, so opening it loads it again.
func TestPhoneLoadFromBeforeTheStreamDoesNotCount(t *testing.T) {
	const tid = "th-2"
	be := &mockMobileBackend{}
	st := seededAppState(be, &mockMobileHubs{})
	slow := &slowLoadBackend{mockMobileBackend: be}
	st.Backend = slow
	sh := NewShell()
	tt := newPhoneTester(t, st, sh)

	slow.meanwhile = func() {
		st.NoteEventStreamStarted()
		tt.Frame()
	}
	sh.history(st, tid).Reload()
	before := be.listMessagesCalls
	sh.history(st, tid).Ensure()
	if n := be.listMessagesCalls - before; n != 1 {
		t.Fatalf("opening the chat loaded it %d times, want 1", n)
	}
}

// A load from the hub before a switch brings nothing back.
func TestPhoneLoadFromTheHubBeforeDoesNotCount(t *testing.T) {
	const tid = "th-1"
	be := &mockMobileBackend{messages: map[string][]protocol.Message{tid: {{ID: "m1", ThreadID: tid, Text: "old hub"}}}}
	st := seededAppState(be, &mockMobileHubs{})
	st.Backend = &slowLoadBackend{mockMobileBackend: be, meanwhile: st.ResetForHubSwitch}
	sh := NewShell()
	sh.history(st, tid).Reload()
	if n := len(st.ActiveMessages[tid]); n != 0 || sh.history(st, tid).Loaded() {
		t.Fatalf("the hub before left %d messages, loaded %v", n, sh.history(st, tid).Loaded())
	}
}
