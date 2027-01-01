package server_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/protocol"
)

// novad hangs, and its connection stays open. The hub notices that, says so, and keeps
// what the user sends, which arrives once when novad goes on. Nothing is started again.
func TestAHungNovadIsNoticed(t *testing.T) {
	t.Parallel()
	link := newSilentLink(t)
	link.silence = 1500 * time.Millisecond
	h := newSleepyHubVia(t, protocol.SandboxProviderBoat, link)
	h.send(protocol.MessageSendParams{Text: "one"})
	h.awaitArrived("one")
	h.awaitTurnEnd()
	row := func() protocol.Host {
		t.Helper()
		got, err := h.cli.HostGet(t.Context(), protocol.HostGetParams{ID: h.hostID})
		if err != nil {
			t.Fatal(err)
		}
		return *got
	}
	if got := row(); got.Status != protocol.HostStatusOnline {
		t.Fatalf("before: %s %q", got.Status, got.LastError)
	}

	link.hold.Lock()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	res, err := h.cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: h.thread, Text: "two", CommandID: "c2"}) // as the apps do
	if err != nil || res.Queued == nil || res.Queued.Mode != protocol.QueuedMessageModeWaiting {
		t.Errorf("answer: %+v %v", res, err)
	}
	says := func() bool {
		got := row()
		return got.Status == protocol.HostStatusError && strings.Contains(got.LastError, "isn't answering")
	}
	waitUntil(t, "the hub to say that it isn't answering", says)
	tryCtx, stop := context.WithTimeout(t.Context(), time.Minute) // It waits for up to two dials.
	defer stop()
	_, err = h.cli.HostConnect(tryCtx, h.hostID) // The user tries it meanwhile.
	if err == nil || tryCtx.Err() != nil || !says() {
		t.Errorf("connect: %v, and then %s %q", err, row().Status, row().LastError)
	}
	if q := h.waiting(); len(q) != 1 || q[0].Text != "two" {
		t.Errorf("waiting: %+v", q)
	}
	link.hold.Unlock()

	h.awaitArrived("one", "two")
	waitUntil(t, "the machine to be online", func() bool { got := row(); return got.Status == protocol.HostStatusOnline && got.LastError == "" })
	if got := h.userMessages(t, h.thread); len(got) != 2 {
		t.Errorf("the chat has %+v", got)
	}
	h.checkAsleep() // It wasn't started again.
}
