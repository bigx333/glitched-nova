package server_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/protocol"
)

func refusedUntil(at time.Time) error {
	return &sandbox.APIError{Provider: protocol.SandboxProviderBoat, StatusCode: http.StatusTooManyRequests, Code: "rate_limited", Message: "Too many starts", RetryAt: at}
}

// awaitReason waits until the apps show why the first message waits on.
func (h *sleepyHub) awaitReason(want string) []protocol.QueuedMessage {
	h.t.Helper()
	waitUntil(h.t, "the reason", func() bool { q := h.waiting(); return len(q) > 0 && strings.Contains(q[0].Reason, want) })
	return h.waiting()
}

// A start that the provider refuses until a time is tried again then, once for all
// messages, and even if the hub would try no more otherwise.
func TestRefusedStartWaitsForItsTime(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	h.hub.SetWaitingPauses()
	h.sleep()
	h.send(protocol.MessageSendParams{Text: "one"})
	h.awaitWake()
	until := time.Now().Add(4 * time.Second)
	h.box.finish <- refusedUntil(until)
	why := "allows no more starts until " + protocol.UTCMinute(until) + ". Nova tries again then."
	h.awaitReason(why)

	if host, err := h.hub.Store().GetHost(t.Context(), h.hostID); err != nil || !strings.Contains(host.LastError, protocol.UTCMinute(until)) {
		t.Errorf("under the sandbox: %q %v", host.LastError, err)
	}
	h.send(protocol.MessageSendParams{Text: "two", Delivery: "queue"})
	cancelled := h.send(protocol.MessageSendParams{Text: "three", Delivery: "queue"}).Queued.ID
	if _, err := h.cli.MessageQueueCancel(t.Context(), protocol.MessageQueueItemParams{ThreadID: h.thread, ItemID: cancelled}); err != nil {
		t.Fatal(err)
	}
	h.checkAsleep()
	q := h.waiting()
	if len(q) != 2 {
		t.Fatalf("waiting: %+v", q)
	}
	for _, m := range q {
		if m.Error != "" || !strings.Contains(m.Reason, why) {
			t.Errorf("waiting: %+v", m)
		}
	}
	h.awaitWake()
	if time.Now().Before(until) {
		t.Errorf("tried %v early", time.Until(until))
	}
	h.box.finish <- nil
	h.awaitArrived("one", "two")
	h.checkAsleep()
	if got := h.userMessages(t, h.thread); len(got) != 2 {
		t.Errorf("the chat has %+v", got)
	}
}

// The user's own start, which the provider allows by now, ends the wait.
func TestStartEndsTheWaitForAnAllowedOne(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	h.sleep()
	h.send(protocol.MessageSendParams{Text: "hello"})
	h.awaitWake()
	h.box.finish <- refusedUntil(time.Now().Add(time.Hour))
	h.awaitReason("allows no more starts")
	_, kirk := h.sender()
	if got := h.tell(kirk, "Use more red", "queue").Item.Title; !strings.Contains(got, "Kept until sleepy is awake. boat.dev allows no more starts until ") || !strings.Contains(got, " Nova tries again then. Don't send it again") {
		t.Errorf("the agent is told %q", got)
	}
	h.checkAsleep()
	h.box.finish <- nil
	if _, err := h.cli.SandboxStart(t.Context(), protocol.SandboxActionParams{ProviderID: h.provider, SandboxID: h.boxID}); err != nil {
		t.Fatal(err)
	}
	h.awaitArrived("hello", "Use more red")
}

// Nothing is left of a wait once the machine was there, even if no message waited then.
func TestStartEndsTheWaitOfACancelledMessage(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	h.sleep()
	id := h.send(protocol.MessageSendParams{Text: "never mind"}).Queued.ID
	h.awaitWake()
	h.box.finish <- refusedUntil(time.Now().Add(time.Hour))
	h.awaitReason("allows no more starts")
	if _, err := h.cli.MessageQueueCancel(t.Context(), protocol.MessageQueueItemParams{ThreadID: h.thread, ItemID: id}); err != nil {
		t.Fatal(err)
	}
	h.box.finish <- nil
	if _, err := h.cli.SandboxStart(t.Context(), protocol.SandboxActionParams{ProviderID: h.provider, SandboxID: h.boxID}); err != nil {
		t.Fatal(err)
	}
	h.awaitWake()
	_, kirk := h.sender()
	h.sleep()
	h.tell(kirk, "Use more red", "queue")
	h.awaitWake()
	h.box.finish <- nil
	h.awaitArrived("Use more red")
}

// Nova doesn't try again by itself what no wait solves. The message stays for the user.
func TestStartThatBoatRefusesForGood(t *testing.T) {
	t.Parallel()
	for want, refusal := range map[string]*sandbox.APIError{
		"deleted the saved disk of this sandbox":            {StatusCode: http.StatusConflict, Code: "snapshot_data_expired"},
		`this sandbox needs. It has the size "large". Move`: {StatusCode: http.StatusForbidden, Code: "machine_class_plan_required", Size: "large", Exists: true},
	} {
		t.Run(refusal.Code, func(t *testing.T) {
			t.Parallel()
			refusal.Provider = protocol.SandboxProviderBoat
			h := newSleepyHub(t, protocol.SandboxProviderBoat)
			h.hub.SetWaitingPauses(time.Millisecond, time.Millisecond)
			h.sleep()
			id := h.send(protocol.MessageSendParams{Text: "hello"}).Queued.ID
			h.awaitWake()
			h.box.finish <- refusal
			waitUntil(t, "the reason", func() bool { q := h.waiting(); return len(q) == 1 && strings.Contains(q[0].Error, want) })
			h.checkAsleep()
			if host, err := h.hub.Store().GetHost(t.Context(), h.hostID); err != nil || !strings.Contains(host.LastError, want) {
				t.Errorf("under the sandbox: %q %v", host.LastError, err)
			}
			h.box.finish <- refusal
			if _, err := h.cli.SandboxStart(t.Context(), protocol.SandboxActionParams{ProviderID: h.provider, SandboxID: h.boxID}); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("the user's start says %v", err)
			}
			h.awaitWake()
			h.retry(id)
			h.awaitWake()
			h.box.finish <- nil
			h.awaitArrived("hello")
		})
	}
}
