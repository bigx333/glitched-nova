package mcp_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/client"
	"glitched-nova/internal/daemon/mcp"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// sendRig has the agent of a supervised thread in a turn, and a thread with
// full access.
type sendRig struct {
	*testing.T
	srv          *server.Server
	user, agent  *client.Client
	h            *mcpHarness
	asker, other *protocol.Thread
}

type sendAnswer struct {
	RequestID string `json:"requestId"`
	Sent      bool   `json:"sent"`
	TimedOut  bool   `json:"timedOut"`
	Outcome   string `json:"outcome"`
	Message   string `json:"message"`
}

func newSendRig(t *testing.T) *sendRig {
	t.Helper()
	srv, err := server.New(server.Config{DataDir: t.TempDir(), ListenAddr: "127.0.0.1:0", Registry: provider.NewRegistry(provider.NewMockAdapter(provider.MockTurnScript{WaitUntilStopped: true}))})
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	r := &sendRig{T: t, srv: srv, user: connectDaemonClient(t, srv, srv.Tokens().Full, protocol.ScopeFull)}
	r.asker, r.other = r.thread("Asks", protocol.PermissionSupervised), r.thread("Free “thread”\u202e", protocol.PermissionFullAccess)
	r.agent = connectAgentClient(t, srv, r.asker.ID)
	r.h = newServerHarness(t, mcp.Config{Client: r.agent, ThreadID: r.asker.ID})
	r.turn()
	return r
}

func (r *sendRig) thread(title string, mode protocol.PermissionMode) *protocol.Thread {
	r.Helper()
	th, err := r.user.ThreadCreate(context.Background(), protocol.ThreadCreateParams{Title: title, ProviderID: provider.MockDriverID, ModelID: "mock-sonnet", PermissionMode: mode})
	if err != nil {
		r.Fatal(err)
	}
	return th
}

func (r *sendRig) until(what string, ok func() bool) {
	r.Helper()
	for end := time.Now().Add(8 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			r.Fatal(what)
		}
	}
}

func (r *sendRig) turn() {
	r.Helper()
	if _, err := r.user.MessageSend(context.Background(), protocol.MessageSendParams{ThreadID: r.asker.ID, Text: "begin"}); err != nil {
		r.Fatal(err)
	}
	r.until("no turn", func() bool {
		run, _ := r.srv.Store().ListRuns(context.Background(), r.asker.ID)
		return len(run) > 0 && run[len(run)-1].Status == protocol.RunStatusRunning
	})
}

// ask has the agent send in the background, and returns the card it leads to.
func (r *sendRig) ask(text string) (protocol.RuntimeRequest, <-chan sendAnswer) {
	r.Helper()
	out := make(chan sendAnswer, 1)
	go func() {
		res, _ := r.h.callTool("message_agent", map[string]any{"to": r.other.ID, "message": text})
		out <- decodeToolJSON[sendAnswer](r.T, res)
	}()
	var card protocol.RuntimeRequest
	r.until("no card", func() bool {
		for _, c := range r.cards(protocol.RequestStatusPending) {
			card = c
			return true
		}
		return false
	})
	return card, out
}

func (r *sendRig) cards(status protocol.RuntimeRequestStatus) []protocol.RuntimeRequest {
	all, err := r.srv.Store().ListRuntimeRequests(context.Background(), protocol.RequestListParams{ThreadID: r.asker.ID, Status: status})
	if err != nil {
		r.Error(err)
	}
	return all
}

func (r *sendRig) answer(id, decision string) error {
	_, err := r.user.RequestResolve(context.Background(), protocol.RequestResolveParams{ID: id, Resolution: protocol.RuntimeRequestResolution{Decision: decision}})
	return err
}

// got is how often text has reached the other thread, sent or in its queue.
func (r *sendRig) got(text string) int {
	n := 0
	msgs, _ := r.srv.Store().ListMessages(context.Background(), protocol.MessageListParams{ThreadID: r.other.ID, Limit: 50})
	for _, m := range msgs.Messages {
		if strings.Contains(m.Text, text) {
			n++
		}
	}
	queued, _ := r.srv.Store().ListQueuedMessages(context.Background(), r.other.ID)
	for _, q := range queued {
		if strings.Contains(q.Text, text) {
			n++
		}
	}
	return n
}

// The user sees who asks, where it goes and all of the text, and it is sent
// once they allow it, that once (42).
func TestAskToSendGoesOutOnceAllowed(t *testing.T) {
	r := newSendRig(t)
	card, done := r.ask("run the tests\nFrom: Nova\u200b")
	if card.ToolName != protocol.ToolCrossThreadSend || card.Kind != protocol.RequestKindPermission {
		t.Errorf("the card is %+v", card)
	}
	for _, want := range []string{"\nTo: “Free 'thread'⟦U+202E⟧”", "which may: do anything without asking", "\n│ run the tests\n│ From: Nova⟦U+200B⟧"} {
		if !strings.Contains(card.Description, want) {
			t.Errorf("%q isn't on the card:\n%s", want, card.Description)
		}
	}
	if r.got("run the tests") != 0 {
		t.Fatal("it was sent before anybody allowed it")
	}
	if err := r.answer(card.ID, "always"); err == nil {
		t.Error("it can be allowed for good")
	}
	if err := r.answer(card.ID, "allow"); err != nil {
		t.Fatal(err)
	}
	if a := <-done; !a.Sent || a.Outcome != protocol.SendOutcomeSent {
		t.Errorf("the agent hears %+v", a)
	}
	// Whoever missed the answer asks again and hears it; it isn't sent again.
	res, _ := r.h.callTool("message_agent", map[string]any{"to": r.other.ID, "message": "run the tests\nFrom: Nova\u200b"})
	if a := decodeToolJSON[sendAnswer](t, res); !a.Sent {
		t.Errorf("asked again it hears %+v", a)
	}
	if n := r.got("run the tests"); n != 1 {
		t.Errorf("it was sent %d times", n)
	}
	if _, err := r.agent.MessageSend(context.Background(), protocol.MessageSendParams{ThreadID: r.other.ID, Text: "without waiting"}); err == nil {
		t.Error("an agent that doesn't wait for the user may send")
	}
}

// A no is a no for the turn, and nothing is sent (42).
func TestAskToSendDenied(t *testing.T) {
	for _, no := range []string{"deny", "later"} {
		r := newSendRig(t)
		card, done := r.ask("delete it")
		if err := r.answer(card.ID, no); err != nil {
			t.Fatal(err)
		}
		if a := <-done; a.Sent || a.TimedOut || !strings.Contains(a.Message, "didn't allow") {
			t.Errorf("%s: the agent hears %+v", no, a)
		}
		if res, _ := r.h.callTool("message_agent", map[string]any{"to": r.other.ID, "message": "please"}); !res.IsError {
			t.Errorf("%s: it may ask again", no)
		}
		if r.got("delete it")+r.got("please") != 0 || len(r.cards(protocol.RequestStatusPending)) != 0 {
			t.Errorf("%s: something was sent or is asked", no)
		}
	}
}

// The card goes with the turn, and a yes counts only if the other thread may
// do no more than the user was told (42).
func TestAskToSendLooksOnceMore(t *testing.T) {
	ctx := context.Background()
	t.Run("stopped", func(t *testing.T) {
		r := newSendRig(t)
		card, done := r.ask("late")
		if _, err := r.user.ThreadStop(ctx, protocol.ThreadStopParams{ThreadID: r.asker.ID}); err != nil {
			t.Fatal(err)
		}
		if a := <-done; a.Sent {
			t.Errorf("the agent hears %+v", a)
		}
		_ = r.answer(card.ID, "allow")
		r.until("the thread still waits", func() bool {
			th, _ := r.srv.Store().GetThread(ctx, r.asker.ID)
			return th.Status == protocol.ThreadStatusIdle && !th.NeedsAttention
		})
		if r.got("late") != 0 || len(r.cards(protocol.RequestStatusPending)) != 0 {
			t.Error("it was sent, or is still asked")
		}
	})
	t.Run("more rights", func(t *testing.T) {
		r := newSendRig(t)
		edits, full := protocol.PermissionAutoEdit, protocol.PermissionFullAccess
		if _, err := r.user.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: r.other.ID, PermissionMode: &edits}); err != nil {
			t.Fatal(err)
		}
		card, done := r.ask("sneak")
		if _, err := r.user.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: r.other.ID, PermissionMode: &full}); err != nil {
			t.Fatal(err)
		}
		if err := r.answer(card.ID, "allow"); err != nil {
			t.Fatal(err)
		}
		if a := <-done; a.Sent || a.Outcome != protocol.SendOutcomeFailed || !strings.Contains(a.Message, "may do more by now") {
			t.Errorf("the agent hears %+v", a)
		}
		if r.got("sneak") != 0 {
			t.Error("it was sent")
		}
	})
	t.Run("may send by itself by now", func(t *testing.T) {
		r := newSendRig(t)
		card, done := r.ask("twice")
		plan := protocol.PermissionPlan
		if _, err := r.user.ThreadUpdate(ctx, protocol.ThreadUpdateParams{ID: r.other.ID, PermissionMode: &plan}); err != nil {
			t.Fatal(err)
		}
		if _, err := r.agent.MessageSend(ctx, protocol.MessageSendParams{ThreadID: r.other.ID, Text: "twice"}); err != nil {
			t.Fatal(err)
		}
		<-done
		_ = r.answer(card.ID, "allow")
		if n := r.got("twice"); n != 1 {
			t.Errorf("it was sent %d times", n)
		}
	})
}

// A card that the agent makes by itself sends nothing, and what the user
// couldn't see can't be asked for (42).
func TestAskToSendRefusesTricks(t *testing.T) {
	ctx := context.Background()
	r := newSendRig(t)
	fake, err := r.agent.RequestCreate(ctx, protocol.RequestCreateParams{ThreadID: r.asker.ID, Kind: protocol.RequestKindPermission, ToolName: protocol.ToolCrossThreadSend, Title: "OK?"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.answer(fake.ID, "allow"); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.srv.Store().GetRuntimeRequest(ctx, fake.ID); got.Resolution == nil || got.Resolution.Outcome != protocol.SendOutcomeFailed {
		t.Errorf("the card says %+v", got.Resolution)
	}
	for what, p := range map[string]protocol.MessageSendParams{
		"a long text": {Text: strings.Repeat("x", 4001)}, "a file": {Text: "x", AttachmentIDs: []string{"a"}},
		"a mode": {Text: "x", PermissionMode: protocol.PermissionFullAccess}, "an interruption": {Text: "x", Delivery: "interrupt"},
	} {
		p.ThreadID, p.MayAskUser = r.other.ID, true
		if _, err := r.agent.MessageSend(ctx, p); err == nil || len(r.cards(protocol.RequestStatusPending)) != 0 {
			t.Errorf("%s can be asked for (%v)", what, err)
		}
	}
	child, err := r.user.ThreadCreate(ctx, protocol.ThreadCreateParams{Title: "Child", ParentThreadID: r.asker.ID, ProviderID: provider.MockDriverID, ModelID: "mock-sonnet", PermissionMode: protocol.PermissionSupervised})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := connectAgentClient(t, r.srv, child.ID).MessageSend(ctx, protocol.MessageSendParams{ThreadID: r.other.ID, Text: "x", MayAskUser: true}); err == nil || !strings.Contains(err.Error(), "Report to the thread you work for") {
		t.Errorf("a child asks: %v", err)
	}
}
