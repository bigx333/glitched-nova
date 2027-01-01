package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/hosts"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/protocol"
)

// sleepyHub is a hub with a thread on a sandbox, which wakes when the test
// lets it (gatedBoat).
type sleepyHub struct {
	remoteAttachmentEnv
	t        *testing.T
	dir      string
	provider protocol.SandboxProviderID
	creds    *sandbox.SecretStore
	box      *gatedBoat
	counts   *countingBoat // box for a hub that is to know how many starts are left
	boxID    string
	thread   string
	asleep   bool // for open
	silence  time.Duration
}

func newSleepyHub(t *testing.T, providerID protocol.SandboxProviderID, turns ...provider.MockTurnScript) *sleepyHub {
	t.Helper()
	return newSleepyHubVia(t, providerID, nil, turns...)
}

// newSleepyHubVia has the hub reach the machine through link.
func newSleepyHubVia(t *testing.T, providerID protocol.SandboxProviderID, link *silentLink, turns ...provider.MockTurnScript) *sleepyHub {
	t.Helper()
	h := &sleepyHub{t: t, dir: t.TempDir(), provider: providerID}
	h.agent = provider.NewMockAdapter(turns...)
	h.peer = startTestServer(t, h.agent)
	h.box = &gatedBoat{
		mockSandboxAdapter: newMockSandboxAdapter(t, providerID, h.peer),
		starting:           make(chan struct{}, 8), finish: make(chan error, 8),
	}
	if link != nil {
		h.silence = link.silence
		go link.serve(strings.TrimPrefix(h.box.edgeEndpoint(h.peer.URL()).HTTPURL, "http://"))
		h.box.via = link.Addr().String()
	}
	h.creds = sandbox.NewSecretStoreWithOptions(sandbox.SecretStoreOptions{DataDir: h.dir, DisableKeychain: true, DisableEnv: true})
	if providerID == protocol.SandboxProviderBoat {
		seedMockBoatOAuth(t, h.creds, "boat_waiting")
	} else if err := h.creds.Set(providerID, map[string]string{sandbox.CredAPIKey: "key_1234"}); err != nil {
		t.Fatal(err)
	}
	h.start()
	created, err := h.cli.SandboxCreate(t.Context(), protocol.SandboxCreateParams{ProviderID: providerID, Name: "sleepy"})
	if err != nil || created.Host == nil {
		t.Fatalf("SandboxCreate: %+v %v", created, err)
	}
	h.hostID, h.boxID = created.Host.ID, created.Sandbox.ID
	h.thread = h.createThread(t, "").ID
	h.list()
	return h
}

func (h *sleepyHub) start() {
	h.t.Helper()
	var box sandbox.Adapter = h.box
	if h.counts != nil {
		box = h.counts
	}
	hub, err := server.New(server.Config{
		DataDir: h.dir, ListenAddr: "127.0.0.1:0", Registry: provider.NewRegistry(provider.NewMockAdapter()),
		Sandboxes: sandbox.NewRegistry(h.creds, box), NovadBinaryPath: stubNovadBinary(h.t),
		SandboxIdleCheckInterval: time.Hour, DisableCLIUpdateChecker: true, PeerSilence: h.silence,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	if err := hub.Start(h.t.Context()); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = hub.Shutdown(context.Background()) })
	h.hub, h.cli = hub, newConnectedClient(h.t, hub, hub.Tokens().Full, protocol.ScopeFull)
}

func (h *sleepyHub) stopHub() {
	h.t.Helper()
	_ = h.cli.Close()
	if err := h.hub.Shutdown(context.Background()); err != nil {
		h.t.Fatal(err)
	}
}

func (h *sleepyHub) sleep() {
	h.t.Helper()
	if _, err := h.cli.SandboxStop(h.t.Context(), protocol.SandboxActionParams{ProviderID: h.provider, SandboxID: h.boxID}); err != nil {
		h.t.Fatal(err)
	}
}

// send sends a message as the app does, with little time for the answer.
func (h *sleepyHub) send(p protocol.MessageSendParams) *protocol.MessageSendResult {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(h.t.Context(), 5*time.Second)
	defer cancel()
	p.ThreadID = h.thread
	res, err := h.cli.MessageSend(ctx, p)
	if err != nil {
		h.t.Fatalf("send %q: %v", p.Text, err)
	}
	return res
}

func (h *sleepyHub) awaitWake() {
	h.t.Helper()
	select {
	case <-h.box.starting:
	case <-time.After(10 * time.Second):
		h.t.Fatal("the machine was not woken")
	}
}

func (h *sleepyHub) list() *protocol.MessageListResult {
	h.t.Helper()
	res, err := h.cli.MessageList(h.t.Context(), protocol.MessageListParams{ThreadID: h.thread, Limit: 50})
	if err != nil {
		h.t.Fatal(err)
	}
	return res
}

// cached returns the hub's copy of the chat.
func (h *sleepyHub) cached(since int64) *protocol.MessageListResult {
	h.t.Helper()
	res, err := h.cli.MessageList(h.t.Context(), protocol.MessageListParams{ThreadID: h.thread, CacheOnly: true, SinceSeq: since})
	if err != nil {
		h.t.Fatal(err)
	}
	return res
}

// waiting returns the queue as the app reads it after a hint.
func (h *sleepyHub) waiting() []protocol.QueuedMessage {
	h.t.Helper()
	res, err := h.cli.MessageQueueList(h.t.Context(), h.thread)
	if err != nil {
		h.t.Fatal(err)
	}
	return slices.DeleteFunc(res.Items, func(q protocol.QueuedMessage) bool { return q.Mode != protocol.QueuedMessageModeWaiting })
}

// arrived returns the texts that the agent on the machine got, in order.
func (h *sleepyHub) arrived() (out []string) {
	for _, s := range h.agent.Sessions() {
		for _, turn := range s.SentTurns() {
			out = append(out, turn.Text)
		}
	}
	return out
}

func (h *sleepyHub) awaitArrived(texts ...string) {
	h.t.Helper()
	waitUntil(h.t, "the messages to arrive", func() bool { return len(h.arrived()) >= len(texts) && len(h.waiting()) == 0 })
	got := h.arrived()
	if !slices.EqualFunc(got, texts, strings.Contains) {
		h.t.Fatalf("the agent got %q, want %q", got, texts)
	}
}

// awaitTurnEnd waits for the agent to be done. While it works, the next message
// goes into that turn, and not into one of its own.
func (h *sleepyHub) awaitTurnEnd() {
	h.t.Helper()
	waitUntil(h.t, "the end of the turn", func() bool {
		th, err := h.peer.Store().GetThread(h.t.Context(), h.thread)
		return err == nil && th.Status == protocol.ThreadStatusIdle && th.ActiveRunID == ""
	})
}

// failWake sends a message whose machine can't be woken.
func (h *sleepyHub) failWake(text string) protocol.QueuedMessage {
	h.t.Helper()
	h.send(protocol.MessageSendParams{Text: text})
	h.awaitWake()
	h.box.finish <- &sandbox.APIError{Provider: h.provider, StatusCode: http.StatusPaymentRequired, Message: "no"}
	waitUntil(h.t, "the reason", func() bool { q := h.waiting(); return len(q) > 0 && q[0].Error != "" })
	q := h.waiting()
	if len(q) != 1 || q[0].Text != text || !strings.Contains(q[0].Error, "out of credits") {
		h.t.Fatalf("waiting: %+v", q)
	}
	return q[0]
}

func (h *sleepyHub) checkAsleep() {
	h.t.Helper()
	time.Sleep(300 * time.Millisecond)
	if len(h.box.starting) != 0 {
		h.t.Fatal("the machine was woken again")
	}
}

func TestMessagesWaitForASleepingMachine(t *testing.T) {
	t.Parallel()
	for _, providerID := range []protocol.SandboxProviderID{protocol.SandboxProviderBoat, protocol.SandboxProviderInstaBox, protocol.SandboxProviderDocker} {
		t.Run(string(providerID), func(t *testing.T) {
			t.Parallel()
			h := newSleepyHub(t, providerID)
			img := testPNG(t, 7)
			att := upload(t, h.cli, h.thread, "shot.png", "image/png", img)
			h.sleep()

			res := h.send(protocol.MessageSendParams{Text: "first", AttachmentIDs: []string{att.ID}, ModelID: "mock-opus", Effort: protocol.EffortHigh, PermissionMode: protocol.PermissionPlan, CommandID: "c1"})
			if res.Queued == nil || res.Queued.Mode != protocol.QueuedMessageModeWaiting || len(res.Queued.Attachments) != 1 {
				t.Fatalf("answer %+v", res)
			}
			h.awaitWake()
			h.send(protocol.MessageSendParams{Text: "second", Delivery: "queue"})
			h.send(protocol.MessageSendParams{Text: "first", AttachmentIDs: []string{att.ID}, CommandID: "c1"}) // sent again
			if q := h.waiting(); len(q) != 2 || q[0].Text != "first" || q[1].Text != "second" || q[0].Error+q[1].Error != "" {
				t.Fatalf("waiting: %+v", q)
			}
			// The app shows the hub's copy of the chat until the machine is awake.
			if res := h.cached(0); len(res.Queue) != 2 {
				t.Fatalf("the hub's copy: %+v", res)
			}

			// The hub restarts while the machine wakes.
			h.stopHub()
			h.start()
			h.awaitWake()
			h.box.finish <- nil
			h.awaitArrived("first", "second")
			h.checkAgentGot(t, 0, []string{"shot.png"}, [][]byte{img})
			if turn := h.agent.Sessions()[0].SentTurns()[0]; turn.Model != "mock-opus" || turn.Effort != protocol.EffortHigh {
				t.Errorf("delivered with %q, %q", turn.Model, turn.Effort)
			}
			if th, err := h.peer.Store().GetThread(t.Context(), h.thread); err != nil || th.PermissionMode != protocol.PermissionPlan {
				t.Errorf("delivered with the access %q %v", th.PermissionMode, err)
			}
			if got := h.userMessages(t, h.thread); len(got) != 2 {
				t.Errorf("the chat has %+v", got)
			}
		})
	}
}

// The turn goes on when a sandbox resumes, and each message reaches it as sent.
func TestWaitingMessagesKeepSteerAndQueue(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat, provider.MockTurnScript{TextChunks: []string{"working"}, WaitUntilStopped: true})
	h.send(protocol.MessageSendParams{Text: "long job"})
	waitUntil(t, "the turn", func() bool { return len(h.arrived()) == 1 })
	h.sleep()
	h.send(protocol.MessageSendParams{Text: "later", Delivery: "queue"})
	h.awaitWake()
	var res protocol.MessageSendResult
	if err := h.cli.Call(t.Context(), protocol.MethodMessageSteer, protocol.MessageSendParams{ThreadID: h.thread, Text: "in red"}, &res); err != nil || res.Queued == nil {
		t.Fatalf("steer: %+v %v", res, err)
	}
	h.box.finish <- nil
	waitUntil(t, "the messages", func() bool { return len(h.waiting()) == 0 })
	// The machine has it by then, and passes it on to the agent on its own.
	waitUntil(t, "the steer", func() bool { return len(h.agent.Sessions()[0].RecordedSteers()) > 0 })
	if steers := h.agent.Sessions()[0].RecordedSteers(); len(steers) != 1 || !strings.Contains(steers[0].Text, "in red") {
		t.Errorf("steered %+v", steers)
	}
	if q := h.list().Queue; len(q) != 1 || q[0].Text != "later" {
		t.Errorf("queued %+v", q)
	}
}

func TestMessageForAMachineThatDoesNotWake(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	h.sleep()
	h.failWake("hello")
	h.checkAsleep()
	h.stopHub()
	h.start()
	h.checkAsleep()
	q := h.waiting()
	if len(q) != 1 || q[0].Error == "" {
		t.Fatalf("waiting after a restart: %+v", q)
	}
	// An app that has the chat already gets the message, too.
	seq := h.cached(0).HighSeq
	if res := h.cached(seq); seq == 0 || res.Unchanged || len(res.Queue) != 1 {
		t.Errorf("since %d: %+v", seq, res)
	}

	retry := protocol.MessageQueueItemParams{ThreadID: h.thread, ItemID: q[0].ID}
	if err := h.cli.Call(t.Context(), protocol.MethodMessageQueueNow, retry, nil); err != nil {
		t.Fatal(err)
	}
	h.awaitWake()
	h.box.finish <- sandbox.ErrMissingCredentials
	waitUntil(t, "the new reason", func() bool { return strings.Contains(h.waiting()[0].Error, "not signed in") })
	h.send(protocol.MessageSendParams{Text: "are you there?", Delivery: "queue"})
	h.awaitWake()
	h.box.finish <- nil
	h.awaitArrived("hello", "are you there?")
}

// wakeErr is a failure that may pass, as the hub gets it.
var wakeErr = errors.New(`sandbox bx_123 started, but failed to set up novad: Get "https://x.example/healthz?_token=s3cret": context deadline exceeded`)

func (h *sleepyHub) retry(id string) {
	h.t.Helper()
	if err := h.cli.Call(h.t.Context(), protocol.MethodMessageQueueNow, protocol.MessageQueueItemParams{ThreadID: h.thread, ItemID: id}, nil); err != nil {
		h.t.Fatal(err)
	}
}

// What could not be delivered goes out when the machine is online, whoever
// woke it, without a retry by the user.
func TestFailedMessagesGoOutOnceTheMachineIsOnline(t *testing.T) {
	t.Parallel()
	for _, id := range []protocol.SandboxProviderID{protocol.SandboxProviderBoat, protocol.SandboxProviderInstaBox, protocol.SandboxProviderDocker} {
		t.Run(string(id), func(t *testing.T) {
			t.Parallel()
			h := newSleepyHub(t, id)
			h.hub.SetWaitingPauses()
			h.sleep()
			h.send(protocol.MessageSendParams{Text: "one"})
			h.awaitWake()
			h.send(protocol.MessageSendParams{Text: "two", Delivery: "queue"})
			for { // The second message can be worth another try.
				h.box.finish <- wakeErr
				waitUntil(t, "the failure", func() bool { q := h.waiting(); return len(h.box.starting) > 0 || len(q) == 2 && q[1].Error != "" })
				if len(h.box.starting) == 0 {
					break
				}
				h.awaitWake()
			}
			q := h.waiting()
			if want := "The machine could not be reached. The message is sent when the machine is online again."; q[0].Error != want || q[1].Error != want {
				t.Fatalf("waiting: %+v", q)
			}
			h.box.finish <- nil
			if _, err := h.cli.HostConnect(t.Context(), h.hostID); err != nil {
				t.Fatal(err)
			}
			h.awaitArrived("one", "two")
			if got := h.userMessages(t, h.thread); len(got) != 2 {
				t.Errorf("the chat has %+v", got)
			}
		})
	}
}

func TestTheHubTriesAgainToWakeAMachine(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	h.hub.SetWaitingPauses(time.Millisecond, 20*time.Millisecond)
	h.sleep()
	h.send(protocol.MessageSendParams{Text: "hello"})
	for range 2 {
		h.awaitWake()
		if q := h.waiting(); len(q) != 1 || q[0].Error != "" {
			t.Fatalf("while the hub still tries: %+v", q)
		}
		h.box.finish <- wakeErr
	}
	h.awaitWake()
	h.box.finish <- nil
	h.awaitArrived("hello")
}

// The user's Retry ends the pause before the next try, and doesn't add one.
func TestRetryMeetsTheAutomaticOne(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	h.hub.SetWaitingPauses(time.Hour)
	h.sleep()
	id := h.send(protocol.MessageSendParams{Text: "hello"}).Queued.ID
	h.awaitWake()
	h.box.finish <- wakeErr
	h.retry(id)
	h.awaitWake()
	h.retry(id) // while it tries
	h.box.finish <- nil
	h.awaitArrived("hello")
	h.checkAsleep()
	if got := h.userMessages(t, h.thread); len(got) != 1 || len(h.arrived()) != 1 {
		t.Errorf("the chat has %+v, the agent got %q", got, h.arrived())
	}
}

// What waits for the machine goes at once after the user's start, not after the pause.
func TestTheUsersStartEndsThePause(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	h.hub.SetWaitingPauses(time.Hour)
	h.sleep()
	h.send(protocol.MessageSendParams{Text: "hello"})
	h.awaitWake()
	h.box.finish <- wakeErr
	h.checkAsleep() // It pauses.
	h.box.finish <- nil
	if _, err := h.cli.SandboxStart(t.Context(), protocol.SandboxActionParams{ProviderID: h.provider, SandboxID: h.boxID}); err != nil {
		t.Fatal(err)
	}
	h.awaitArrived("hello")
}

// A Retry or a new message during the last try is not lost when that fails.
func TestRetryDuringTheLastTry(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	h.hub.SetWaitingPauses()
	h.sleep()
	id := h.send(protocol.MessageSendParams{Text: "hello"}).Queued.ID
	h.awaitWake()
	h.retry(id)
	h.box.finish <- wakeErr
	h.awaitWake()
	h.send(protocol.MessageSendParams{Text: "and this", Delivery: "queue"})
	h.box.finish <- sandbox.ErrMissingCredentials
	h.awaitWake()
	h.box.finish <- nil
	h.awaitArrived("hello", "and this")
}

// What won't pass shows at once, not after the wait for the machine to start.
func TestProviderRefusesWhileTheMachineStarts(t *testing.T) {
	t.Parallel()
	for want, look := range map[string]func() (protocol.SandboxInstance, error){
		"not signed in": func() (protocol.SandboxInstance, error) {
			return protocol.SandboxInstance{}, &sandbox.APIError{StatusCode: http.StatusUnauthorized, Message: "no"}
		},
		"no longer exists": func() (protocol.SandboxInstance, error) {
			return protocol.SandboxInstance{ID: "sbx-1", State: "destroyed"}, nil
		},
	} {
		t.Run(want, func(t *testing.T) {
			t.Parallel()
			h := newSleepyHub(t, protocol.SandboxProviderDocker)
			h.sleep()
			h.box.look = look
			h.send(protocol.MessageSendParams{Text: "hello"})
			h.awaitWake()
			h.box.finish <- nil
			waitUntil(t, "the reason", func() bool { q := h.waiting(); return len(q) == 1 && strings.Contains(q[0].Error, want) })
		})
	}
}

func TestWhyAMachineIsNotReached(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		err       error
		want      string
		temporary bool
	}{
		{wakeErr, "could not be reached", true},
		{protocol.NewRPCError(protocol.ErrCodeUnavailable, "bx_123", true), "could not be reached", true},
		{&sandbox.APIError{StatusCode: http.StatusBadGateway, Message: "bx_123"}, "could not be reached", true},
		{&sandbox.APIError{StatusCode: http.StatusForbidden, Message: "bx_123"}, "not signed in", false},
		{&sandbox.APIError{Provider: protocol.SandboxProviderBoat, StatusCode: http.StatusTooManyRequests, Code: "rate_limited", Message: "bx_123", RetryAt: time.Date(2027, 1, 1, 0, 33, 30, 0, time.UTC)},
			"allows no more starts until 2027-01-01T00:34Z.", true},
		{&sandbox.APIError{Provider: protocol.SandboxProviderBoat, StatusCode: http.StatusTooManyRequests, Code: "limit_reached", Message: "10 sandboxes run already"}, "limit is reached: 10 sandboxes run already", true},
		{&sandbox.APIError{Provider: protocol.SandboxProviderBoat, StatusCode: http.StatusTooManyRequests, Code: "trial_compute_limit_reached", Message: "End the trial"}, "limit is reached: End the trial", false},
		{&sandbox.APIError{Provider: protocol.SandboxProviderInstaBox, StatusCode: http.StatusConflict, Code: "machine_cooldown", Message: "It ran for 480 minutes.", RetryAt: time.Date(2027, 1, 1, 5, 10, 0, 0, time.UTC)},
			"InstaBox lets this machine rest until 2027-01-01T05:10Z: It ran for 480 minutes.", true},
		{hosts.ErrHostIdentityMismatch, "refused to connect", false},
		{hosts.ErrTLSDowngrade, "refused to connect", false},
		{protocol.NewRPCError(protocol.ErrCodeConflict, "bx_123", false), "refused to connect", false},
		{protocol.NewRPCError(protocol.ErrCodeNotFound, "bx_123", false), "no longer exists", false},
	} {
		got, temporary := server.WhyNotReached(fmt.Errorf("hosts: wake sandbox bx_123: %w", tc.err))
		if !strings.Contains(got, tc.want) || strings.Contains(got, "bx_123") || temporary != tc.temporary {
			t.Errorf("%v: %q, temporary %v", tc.err, got, temporary)
		}
	}
}

func TestCancelBetweenTwoTries(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	h.hub.SetWaitingPauses(100 * time.Millisecond)
	h.sleep()
	id := h.send(protocol.MessageSendParams{Text: "never mind"}).Queued.ID
	h.awaitWake()
	h.box.finish <- wakeErr
	if err := h.cli.Call(t.Context(), protocol.MethodMessageQueueCancel, protocol.MessageQueueItemParams{ThreadID: h.thread, ItemID: id}, nil); err != nil {
		t.Fatal(err)
	}
	h.checkAsleep()
	h.send(protocol.MessageSendParams{Text: "this one"})
	h.awaitWake()
	h.box.finish <- nil
	h.awaitArrived("this one")
}

func TestLogsHaveNoURLSecrets(t *testing.T) {
	t.Parallel()
	got := server.WithoutURLSecrets(`Get "https://me:pw@x.example/healthz?_token=s3cret&a=b": EOF, wss://y.example/ws?k=s3cret#s3cret`)
	if want := `Get "https://x.example/healthz": EOF, wss://y.example/ws`; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	for text, want := range map[string]string{
		"'https://x.example/a.git#s3cret/': no":             "'https://x.example/a.git': no",
		"HTTPS://s3cret@x.example/a@2 b@c":                  "HTTPS://x.example/a@2 b@c",
		"ssh://git:s3cret@x.example:22/a?k=s3cret.":         "ssh://x.example:22/a.",
		"'https://me:it's3cret@x.example/a?k='s3cret'x'":    "'https://x.example/a'",
		"https://x.example/it's?k=s3cret\nnext":             "https://x.example/it's\nnext",
		`"https://x.example","https://me:s3cret@y.example"`: `"https://x.example","https://y.example"`,
		"git@x.example:a/b.git is there?":                   "git@x.example:a/b.git is there?",
	} {
		if got := server.WithoutURLSecrets(text); got != want {
			t.Errorf("%s became\n%s, want\n%s", text, got, want)
		}
	}
}

func TestCancelAMessageThatWaits(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	h.sleep()
	one := h.send(protocol.MessageSendParams{Text: "one"}).Queued
	h.awaitWake()
	two := h.send(protocol.MessageSendParams{Text: "two"}).Queued
	cancel := func(id string) error {
		return h.cli.Call(t.Context(), protocol.MethodMessageQueueCancel, protocol.MessageQueueItemParams{ThreadID: h.thread, ItemID: id}, nil)
	}
	if err := cancel(two.ID); err != nil {
		t.Fatal(err)
	}
	if err := cancel(one.ID); err != nil {
		t.Errorf("cancel while the machine wakes: %v", err)
	}
	if q := h.waiting(); len(q) != 0 {
		t.Fatalf("waiting: %+v", q)
	}
	h.box.finish <- nil
	waitUntil(t, "the machine to wake", func() bool {
		host, err := h.cli.HostGet(t.Context(), protocol.HostGetParams{ID: h.hostID})
		return err == nil && host.Status == protocol.HostStatusOnline
	})
	h.send(protocol.MessageSendParams{Text: "three"})
	h.awaitArrived("three")
}

func TestMessageForAMachineOutOfReach(t *testing.T) {
	t.Parallel()
	for _, id := range []protocol.SandboxProviderID{protocol.SandboxProviderBoat, protocol.SandboxProviderInstaBox, protocol.SandboxProviderDocker} {
		t.Run(string(id), func(t *testing.T) {
			t.Parallel()
			testOutOfReach(t, id)
		})
	}
}

func testOutOfReach(t *testing.T, providerID protocol.SandboxProviderID) {
	h := newSleepyHub(t, providerID)
	if err := h.peer.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	res, err := h.cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: h.thread, Text: "hello", CommandID: "c1"})
	if err != nil || res.Queued == nil || res.Queued.ID != "c1" {
		t.Fatalf("answer %+v %v", res, err)
	}
	for _, q := range [][]protocol.QueuedMessage{h.waiting(), h.list().Queue} {
		if len(q) != 1 {
			t.Fatalf("waiting: %+v", q)
		}
	}
	// Nor does it take a copy of the chat to see the message.
	if err := h.hub.Store().DeleteRemoteThreadHistoryCache(t.Context(), h.hostID, h.thread); err != nil {
		t.Fatal(err)
	}
	if q := h.list().Queue; len(q) != 1 {
		t.Fatalf("waiting in a chat without a copy: %+v", q)
	}
}

// Messages sent at the same time, without waiting for an answer, keep their order.
func TestMessagesKeepTheirOrder(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	h.sleep()
	conn, _, err := websocket.Dial(t.Context(), h.hub.WSURL(), &websocket.DialOptions{HTTPHeader: http.Header{"X-Nova-Token": {h.hub.Tokens().Full}}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	const n = 40
	for i := range n {
		params, _ := json.Marshal(protocol.MessageSendParams{ThreadID: h.thread, Text: fmt.Sprintf("%02d", i)})
		frame, _ := json.Marshal(protocol.Request{ID: uint64(i + 1), Method: protocol.MethodMessageSend, Params: params})
		if err := conn.Write(t.Context(), websocket.MessageText, append(frame, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, "the messages", func() bool { return len(h.waiting()) == n })
	for i, q := range h.waiting() {
		if q.Text != fmt.Sprintf("%02d", i) {
			t.Fatalf("message %d is %q", i, q.Text)
		}
	}
}

// silentLink passes connections on to a machine, whose answers it can hold back.
// It can also break: then all connections end.
type silentLink struct {
	net.Listener
	hold      sync.RWMutex
	down      atomic.Bool // takes no new connections
	noFiles   atomic.Bool // breaks when the hub sends a file
	files     atomic.Int32
	noPlans   atomic.Bool // the machine doesn't say that it knows of CapabilityPlanAccess
	loseReply atomic.Bool // breaks when the machine says that it gave the access, and is down then
	silent    atomic.Bool // with loseReply: nothing more comes through instead
	conns     sync.Map
	silence   time.Duration // the hub's limit, if not the usual one
}

func (l *silentLink) breakAll() {
	l.conns.Range(func(c, _ any) bool { _ = c.(net.Conn).Close(); return true })
}

// Write looks at what the hub sends.
func (l *silentLink) Write(p []byte) (int, error) {
	if l.noFiles.Load() && bytes.Contains(p, []byte("POST /api/attachments")) {
		l.files.Add(1)
		l.breakAll()
	}
	return len(p), nil
}

func newSilentLink(t *testing.T) *silentLink {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return &silentLink{Listener: ln}
}

func (l *silentLink) serve(addr string) {
	for {
		in, err := l.Accept()
		if err != nil {
			return
		}
		out, err := net.Dial("tcp", addr)
		if err != nil || l.down.Load() {
			_ = in.Close()
			continue
		}
		l.conns.Store(in, nil)
		go func() { _, _ = io.Copy(io.MultiWriter(l, out), in); _ = out.Close() }()
		go func() {
			defer in.Close()
			buf := make([]byte, 32<<10)
			for {
				n, err := out.Read(buf)
				if l.noPlans.Load() {
					copy(buf, bytes.ReplaceAll(buf[:n], []byte(protocol.CapabilityPlanAccess), []byte("plan-nothing")[:len(protocol.CapabilityPlanAccess)]))
				}
				if bytes.Contains(buf[:n], []byte(`"accessGiven":"`)) && l.loseReply.CompareAndSwap(true, false) {
					l.down.Store(true)
					if !l.silent.Load() {
						l.breakAll()
					}
				}
				if l.silent.Load() && l.down.Load() && err == nil {
					continue
				}
				l.hold.RLock()
				_, werr := in.Write(buf[:n])
				l.hold.RUnlock()
				if err != nil || werr != nil {
					return
				}
			}
		}()
	}
}

// The machine takes the message, but its answer doesn't come. The hub answers
// before the app gives up, and the message still arrives once.
func TestMessageThatTheMachineDoesNotAnswer(t *testing.T) {
	t.Parallel()
	link := newSilentLink(t)
	h := newSleepyHubVia(t, protocol.SandboxProviderBoat, link)
	h.send(protocol.MessageSendParams{Text: "one"})
	h.awaitArrived("one")
	h.awaitTurnEnd()

	link.hold.Lock()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	res, err := h.cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: h.thread, Text: "two", CommandID: "c2"})
	if got := h.arrived(); len(got) != 2 {
		t.Errorf("before the hub sends it again, the agent got %q", got)
	}
	if q := h.waiting(); len(q) != 1 {
		t.Errorf("waiting while the machine is silent: %+v", q)
	}
	link.hold.Unlock()
	if err != nil || res.Queued == nil || res.Queued.ID != "c2" {
		t.Fatalf("answer %+v %v", res, err)
	}
	h.awaitArrived("one", "two")
	if got := h.userMessages(t, h.thread); len(got) != 2 {
		t.Errorf("the chat has %+v", got)
	}
}

// The machine comes online again and again, but the check before a send fails.
// After the first round, each connection gets one try.
func TestWakesThatFailWhileTheMachineConnects(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	h.hub.SetWaitingPauses(time.Millisecond, time.Millisecond)
	h.sleep()
	id := h.send(protocol.MessageSendParams{Text: "hello"}).Queued.ID
	fail := func(tries int, online bool) {
		t.Helper()
		for range tries {
			h.awaitWake()
			if online {
				h.hub.MachineOnline(h.hostID)
			}
			h.box.finish <- wakeErr
		}
		waitUntil(t, "the hub to give up", func() bool { return h.waiting()[0].Error != "" })
		h.checkAsleep()
	}
	fail(4, true) // one more than usual, for the connection during the last
	for range 4 {
		h.hub.MachineOnline(h.hostID)
		fail(1, false)
	}
	h.retry(id)
	fail(3, false)
	h.hub.MachineOnline(h.hostID)
	h.awaitWake()
	h.box.finish <- nil
	h.awaitArrived("hello")
}

// The hub can't write that it sends the message. It doesn't try on and on, and
// the message waits.
func TestStoreFailsBeforeTheSend(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	h.hub.SetWaitingPauses() // The first wake is the last.
	h.sleep()
	sql := func(query string) {
		t.Helper()
		if _, err := h.hub.Store().WriteTx(t.Context(), []sqlite.Statement{{SQL: query}}); err != nil {
			t.Fatal(err)
		}
	}
	sql(`CREATE TRIGGER no_send BEFORE UPDATE ON waiting_messages WHEN NEW.sends > OLD.sends BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	id := h.send(protocol.MessageSendParams{Text: "hello"}).Queued.ID
	h.awaitWake()
	h.box.finish <- nil
	waitUntil(t, "the machine to wake", func() bool {
		host, err := h.cli.HostGet(t.Context(), protocol.HostGetParams{ID: h.hostID})
		return err == nil && host.Status == protocol.HostStatusOnline
	})
	for range 3 {
		h.hub.MachineOnline(h.hostID)
		time.Sleep(200 * time.Millisecond)
		if q := h.waiting(); len(q) != 1 || q[0].Error != "" {
			t.Fatalf("the machine was reached, waiting %+v", q)
		}
	}
	sql(`DROP TRIGGER no_send`)
	time.Sleep(300 * time.Millisecond)
	if q := h.waiting(); len(h.arrived()) != 0 || len(q) != 1 || q[0].Error != "" {
		t.Fatalf("still trying: the agent got %q, waiting %+v", h.arrived(), q)
	}
	h.retry(id)
	h.awaitArrived("hello")
}

// The hub stopped during the last send that was left.
func TestRestartAfterTheLastSend(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	h.sleep()
	id := h.send(protocol.MessageSendParams{Text: "hello"}).Queued.ID
	h.awaitWake()
	for range 6 {
		if _, err := h.hub.Store().CountWaitingSend(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	h.stopHub()
	h.start()
	waitUntil(t, "the hub to give up", func() bool { return h.waiting()[0].Error == "The machine did not answer." })
	h.checkAsleep()
	h.retry(id)
	h.awaitWake()
	h.box.finish <- nil
	h.awaitArrived("hello")
}

// The connection ends before the machine's answer to a message. The user can
// cancel it from then on, and otherwise it goes out again when the machine is
// back, which knows that it has it.
func TestConnectionEndsWhileSending(t *testing.T) {
	t.Parallel()
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancelled=%v", cancelled), func(t *testing.T) {
			t.Parallel()
			link := newSilentLink(t)
			h := newSleepyHubVia(t, protocol.SandboxProviderBoat, link)
			h.hub.SetWaitingPauses(time.Hour)
			h.send(protocol.MessageSendParams{Text: "one"})
			h.awaitArrived("one")
			h.awaitTurnEnd()

			link.hold.Lock()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			if _, err := h.cli.MessageSend(ctx, protocol.MessageSendParams{ThreadID: h.thread, Text: "two", CommandID: "c2"}); err != nil {
				t.Error(err)
			}
			link.down.Store(true)
			link.breakAll()
			link.hold.Unlock()
			if cancelled {
				waitUntil(t, "the message to be cancelled", func() bool {
					return h.cli.Call(t.Context(), protocol.MethodMessageQueueCancel, protocol.MessageQueueItemParams{ThreadID: h.thread, ItemID: "c2"}, nil) == nil
				})
			}
			link.down.Store(false)
			h.awaitArrived("one", "two")
			if got := h.userMessages(t, h.thread); len(got) != 2 {
				t.Errorf("the chat has %+v", got)
			}
		})
	}
}

// A message that breaks each connection doesn't hold up another thread's, and
// the hub stops trying it, though the machine comes back each time, also after a
// restart of the hub.
func TestMessageThatBreaksTheConnection(t *testing.T) {
	t.Parallel()
	link := newSilentLink(t)
	h := newSleepyHubVia(t, protocol.SandboxProviderBoat, link)
	h.hub.SetWaitingPauses(time.Millisecond, time.Millisecond)
	other := h.createThread(t, "").ID
	att := upload(t, h.cli, h.thread, "shot.png", "image/png", testPNG(t, 9))
	h.sleep()
	link.noFiles.Store(true)
	id := h.send(protocol.MessageSendParams{Text: "with a file", AttachmentIDs: []string{att.ID}}).Queued.ID
	h.awaitWake()
	h.send(protocol.MessageSendParams{Text: "after it", Delivery: "queue"})
	if _, err := h.cli.MessageSend(t.Context(), protocol.MessageSendParams{ThreadID: other, Text: "elsewhere"}); err != nil {
		t.Fatal(err)
	}
	h.box.finish <- nil
	waitUntil(t, "the other thread's message", func() bool { return len(h.arrived()) > 0 })
	waitUntil(t, "the hub to give up", func() bool {
		q := h.waiting()
		return len(q) == 2 && q[0].Error == "The machine did not answer." && q[1].Error == q[0].Error
	})
	files := link.files.Load()
	time.Sleep(2500 * time.Millisecond) // The hub connects again after 1 second.
	h.stopHub()
	h.start()
	if _, err := h.cli.HostConnect(t.Context(), h.hostID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)
	if n := link.files.Load(); n != files || !strings.Contains(strings.Join(h.arrived(), "|"), "elsewhere") || len(h.arrived()) != 1 {
		t.Fatalf("%d uploads, then %d, the agent got %q", files, n, h.arrived())
	}
	link.noFiles.Store(false)
	h.retry(id)
	h.awaitArrived("elsewhere", "with a file", "after it")
}

func TestMessageWaitingForADeletedMachine(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	h.sleep()
	id := h.failWake("remember this").ID
	h.box.vanish(h.boxID)
	if _, err := h.cli.SandboxList(t.Context(), protocol.SandboxListParams{ProviderID: h.provider, Refresh: true}); err != nil {
		t.Fatal(err)
	}
	h.stopHub()
	h.start()
	for _, q := range [][]protocol.QueuedMessage{h.waiting(), h.list().Queue} {
		if len(q) != 1 || q[0].Text != "remember this" || !strings.Contains(q[0].Error, "deleted") {
			t.Fatalf("waiting: %+v", q)
		}
	}
	item := protocol.MessageQueueItemParams{ThreadID: h.thread, ItemID: id}
	if err := h.cli.Call(t.Context(), protocol.MethodMessageQueueNow, item, nil); err == nil || !strings.Contains(err.Error(), "deleted") {
		t.Errorf("retry: %v", err)
	}
	if err := h.cli.Call(t.Context(), protocol.MethodMessageQueueCancel, item, nil); err != nil || len(h.waiting()) != 0 {
		t.Errorf("discard: %v, left %+v", err, h.waiting())
	}
}
