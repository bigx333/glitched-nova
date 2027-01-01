package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"
	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/sandbox"
	"glitched-nova/internal/daemon/secrets"
	"glitched-nova/internal/daemon/server"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

func asksToRun(command string) provider.MockTurnScript {
	return provider.MockTurnScript{TextChunks: []string{"done"}, Requests: []provider.MockRequestScript{
		{ID: "ask", Kind: protocol.RequestKindPermission, Title: "Allow Bash", ToolName: "Bash", Command: command},
	}}
}

// askAndSleep has the agent ask for something, and the machine sleep then.
func (h *sleepyHub) askAndSleep() protocol.RuntimeRequest {
	h.t.Helper()
	h.send(protocol.MessageSendParams{Text: "work"})
	waitUntil(h.t, "the card", func() bool { return len(h.open()) == 1 })
	card := h.open()[0]
	h.sleep()
	h.asleep = true
	return card
}

// open returns the thread's open cards as the hub shows them with the chat. A
// list of the cards alone has to agree.
func (h *sleepyHub) open() (out []protocol.RuntimeRequest) {
	h.t.Helper()
	chat := h.cached(0)
	if !h.asleep {
		chat = h.list()
	}
	for _, r := range chat.Requests {
		if r.Status == protocol.RequestStatusPending {
			out = append(out, r)
		}
	}
	return out
}

func (h *sleepyHub) checkOpen(want int) {
	h.t.Helper()
	if got := h.open(); len(got) != want {
		h.t.Errorf("open cards with the chat: %+v, want %d", got, want)
	}
	if res, err := h.cli.RequestList(h.t.Context(), protocol.RequestListParams{ThreadID: h.thread, Status: protocol.RequestStatusPending}); err != nil || len(res.Requests) != want {
		h.t.Errorf("open cards by themselves: %+v %v, want %d", res, err, want)
	}
	threads, err := h.cli.ThreadList(h.t.Context(), protocol.ThreadListParams{})
	if err != nil {
		h.t.Fatal(err)
	}
	for _, th := range threads.Threads {
		if th.ID == h.thread && (th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting) != (want > 0) {
			h.t.Errorf("the thread in the list: %q, needs attention %v, with %d open cards", th.Status, th.NeedsAttention, want)
		}
	}
}

func (h *sleepyHub) wake() {
	h.box.finish <- nil
	h.asleep = false
}

func (h *sleepyHub) resolve(id string, res protocol.RuntimeRequestResolution) *protocol.RequestResolveResult {
	h.t.Helper()
	ctx, cancel := context.WithTimeout(h.t.Context(), 5*time.Second)
	defer cancel()
	out, err := h.cli.RequestResolve(ctx, protocol.RequestResolveParams{ID: id, ThreadID: h.thread, HostID: h.hostID, Resolution: res})
	if err != nil {
		h.t.Fatalf("answer: %v", err)
	}
	return out
}

// restsAfterRestart has the turn not go on by itself after the next restart, as if
// it had done so once already.
func (h *sleepyHub) restsAfterRestart() {
	h.t.Helper()
	if _, err := h.peer.Store().WriteTx(h.t.Context(), []sqlite.Statement{{SQL: `UPDATE runs SET continues = 'user' WHERE thread_id = ?`, Args: []any{h.thread}}}); err != nil {
		h.t.Fatal(err)
	}
}

// restartPeer ends the novad on the machine and starts another on its data. If
// killed, that is the data as it was while the first still ran.
func (h *sleepyHub) restartPeer(killed bool, turns ...provider.MockTurnScript) {
	h.t.Helper()
	dir := h.peer.Store().DataDir()
	if killed {
		dir = h.t.TempDir()
		if err := os.CopyFS(dir, os.DirFS(h.peer.Store().DataDir())); err != nil {
			h.t.Fatal(err)
		}
	}
	if err := h.peer.Shutdown(context.Background()); err != nil {
		h.t.Fatal(err)
	}
	h.agent = provider.NewMockAdapter(turns...)
	peer, err := server.New(server.Config{DataDir: dir, ListenAddr: "127.0.0.1:0", Version: "0.1.0-test", BuildID: "test-build-1", Registry: provider.NewRegistry(h.agent)})
	if err != nil {
		h.t.Fatal(err)
	}
	if err := peer.Start(context.Background()); err != nil {
		h.t.Fatal(err)
	}
	h.t.Cleanup(func() { _ = peer.Shutdown(context.Background()) })
	h.peer = peer
	h.box.mu.Lock()
	h.box.targetServer = peer
	clear(h.box.sandboxTargets)
	h.box.mu.Unlock()
}

func (h *sleepyHub) resolutions() (out []provider.MockRecordedResolution) {
	for _, s := range h.agent.Sessions() {
		out = append(out, s.RecordedResolutions()...)
	}
	return out
}

func TestAnswerWakesItsMachine(t *testing.T) {
	t.Parallel()
	for _, id := range []protocol.SandboxProviderID{protocol.SandboxProviderBoat, protocol.SandboxProviderInstaBox, protocol.SandboxProviderDocker} {
		t.Run(string(id), func(t *testing.T) {
			t.Parallel()
			h := newSleepyHub(t, id, asksToRun("make"))
			card := h.askAndSleep()
			h.checkOpen(1)
			if res := h.resolve(card.ID, protocol.RuntimeRequestResolution{Decision: "allow"}); res.AlreadyAnswered || res.Status != protocol.RequestStatusResolved {
				t.Fatalf("answer: %+v", res)
			}
			h.awaitWake()
			if q := h.waiting(); len(q) != 1 || q[0].Text != `Your answer to "Allow Bash": Allow` || q[0].Error != "" {
				t.Fatalf("waiting: %+v", q)
			}
			h.checkOpen(0)
			if res := h.resolve(card.ID, protocol.RuntimeRequestResolution{Decision: "deny"}); !res.AlreadyAnswered || res.Resolution.Decision != "allow" {
				t.Errorf("a second answer: %+v", res)
			}
			h.stopHub()
			h.start()
			h.awaitWake()
			h.checkOpen(0)
			h.wake()
			waitUntil(t, "the answer", func() bool { return len(h.resolutions()) == 1 && len(h.waiting()) == 0 })
			if got := h.resolutions()[0].Resolution["decision"]; got != "allow" {
				t.Errorf("the agent got %v", got)
			}
			h.awaitTurnEnd()
			h.awaitArrived("work") // It goes on with its turn.
			h.checkOpen(0)
		})
	}
}

func TestCancelledAnswerOpensItsCardAgain(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat, asksToRun("make"))
	card := h.askAndSleep()
	h.resolve(card.ID, protocol.RuntimeRequestResolution{Decision: "allow"})
	h.awaitWake()
	h.box.finish <- &sandbox.APIError{Provider: h.provider, StatusCode: http.StatusPaymentRequired, Message: "no"}
	waitUntil(t, "the reason", func() bool { return strings.Contains(h.waiting()[0].Error, "out of credits") })
	h.checkOpen(0)
	if th, err := h.cli.ThreadGet(t.Context(), h.thread); err != nil || th.NeedsAttention || th.Status == protocol.ThreadStatusWaiting {
		t.Errorf("the thread: %+v %v", th, err)
	}
	q := h.waiting()
	if err := h.cli.Call(t.Context(), protocol.MethodMessageQueueCancel, protocol.MessageQueueItemParams{ThreadID: h.thread, ItemID: q[0].ID}, nil); err != nil {
		t.Fatal(err)
	}
	h.checkOpen(1)
	h.checkAsleep()
	h.resolve(card.ID, protocol.RuntimeRequestResolution{Decision: "deny"})
	h.awaitWake()
	h.wake()
	waitUntil(t, "the answer", func() bool { return len(h.resolutions()) == 1 })
	if got := h.resolutions()[0].Resolution["decision"]; got != "deny" {
		t.Errorf("the agent got %v", got)
	}
}

// The turn that asked is gone when the machine's novad has restarted. The
// decision then comes as a message, and allows nothing by itself.
func TestAnswerAfterTheMachineRestarted(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		killed   bool
		decision string
		note     string
		want     string
	}{
		"killed, allow":  {true, "allow", "", "grants no permission"},
		"stopped, allow": {false, "always", "", "grants no permission"},
		"killed, deny":   {true, "deny", "Keep the build", "Go on without it."},
		"stopped, deny":  {false, "deny", "", "Go on without it."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newSleepyHub(t, protocol.SandboxProviderBoat, asksToRun("rm -r build"))
			card := h.askAndSleep()
			if card.ProviderID == "" {
				t.Error("the card doesn't name its agent")
			}
			h.restsAfterRestart()
			h.restartPeer(c.killed, asksToRun("rm -r build"))
			h.resolve(card.ID, protocol.RuntimeRequestResolution{Decision: c.decision, Note: c.note})
			h.awaitWake()
			h.wake()
			h.awaitArrived(c.want)
			if got := h.arrived()[0]; !strings.Contains(got, `"rm -r build"`) || !strings.HasSuffix(got, c.note) {
				t.Errorf("the agent was told %q", got)
			}
			// The same command needs a new answer.
			waitUntil(t, "the new card", func() bool { return len(h.open()) == 1 })
			if again := h.open()[0]; again.ID == card.ID || len(h.resolutions()) != 0 {
				t.Errorf("card %+v, answers %+v", again, h.resolutions())
			}
			if got := h.userMessages(t, h.thread); len(got) != 2 {
				t.Errorf("the chat has %+v", got)
			}
		})
	}
}

// The thread goes on by itself before the answer arrives, and asks again. The user
// learns that the answer wasn't used, and the new card is theirs to answer.
func TestAnswerAfterTheThreadWentOn(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		killed   bool
		decision string
	}{"killed, allow": {true, "allow"}, "stopped, deny": {false, "deny"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newSleepyHub(t, protocol.SandboxProviderBoat, asksToRun("rm -r build"))
			card := h.askAndSleep()
			h.restartPeer(c.killed, asksToRun("rm -r build"))
			waitUntil(t, "the agent to ask again", func() bool {
				open, err := h.peer.Store().ListRuntimeRequests(t.Context(), protocol.RequestListParams{ThreadID: h.thread, Status: protocol.RequestStatusPending})
				return err == nil && len(open) == 1
			})
			h.resolve(card.ID, protocol.RuntimeRequestResolution{Decision: c.decision})
			h.awaitWake()
			h.wake()
			waitUntil(t, "the notice", func() bool { q := h.waiting(); return len(q) == 1 && strings.Contains(q[0].Error, "was not used") })
			waitUntil(t, "the new card", func() bool { return len(h.open()) == 1 })
			if again := h.open()[0]; again.ID == card.ID || len(h.resolutions()) != 0 {
				t.Errorf("card %+v, answers %+v", again, h.resolutions())
			}
			if got := h.arrived(); len(got) != 1 || !strings.Contains(got[0], protocol.ContinuePrompt) {
				t.Errorf("the agent got %q", got)
			}
		})
	}
}

func TestAnswerThatComesTooLate(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat, asksToRun("make"))
	card := h.askAndSleep()
	h.resolve(card.ID, protocol.RuntimeRequestResolution{Decision: "allow"})
	h.awaitWake()
	h.send(protocol.MessageSendParams{Text: "and then?", Delivery: "queue"})
	// Somebody answers on the machine itself.
	there := newConnectedClient(t, h.peer, h.peer.Tokens().Full, protocol.ScopeFull)
	if _, err := there.RequestResolve(t.Context(), protocol.RequestResolveParams{ID: card.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "deny"}}); err != nil {
		t.Fatal(err)
	}
	h.wake()
	waitUntil(t, "the message", func() bool { return len(h.arrived()) == 2 })
	waitUntil(t, "the notice", func() bool { q := h.waiting(); return len(q) == 1 && strings.Contains(q[0].Error, "was not used") })
	if got := h.resolutions(); len(got) != 1 || got[0].Resolution["decision"] != "deny" {
		t.Errorf("the agent got %+v", got)
	}
	h.checkOpen(0)
}

// The machine had the answer, but its reply was lost: that is no notice.
func TestAnswerThatArrivedBefore(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat, asksToRun("make"))
	card := h.askAndSleep()
	h.resolve(card.ID, protocol.RuntimeRequestResolution{Decision: "allow"})
	h.awaitWake()
	there := newConnectedClient(t, h.peer, h.peer.Tokens().Full, protocol.ScopeFull)
	if err := there.CallWithCommandID(t.Context(), protocol.MethodRequestResolve, h.waiting()[0].ID, protocol.RequestResolveParams{ID: card.ID, Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}}, nil); err != nil {
		t.Fatal(err)
	}
	h.wake()
	waitUntil(t, "the end of the wait", func() bool { q := h.waiting(); return len(q) == 0 || q[0].Error != "" })
	if q := h.waiting(); len(q) != 0 || len(h.resolutions()) != 1 {
		t.Errorf("waiting: %+v, the agent got %+v", q, h.resolutions())
	}
}

func TestCredentialsWaitInMemoryOnly(t *testing.T) {
	t.Parallel()
	const secret = "made_up_value_7391"
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	created, err := h.cli.RequestCreate(t.Context(), protocol.RequestCreateParams{
		ThreadID: h.thread, Kind: protocol.RequestKindEnvRequest, Title: "Key", EnvFields: []protocol.EnvRequestField{{Key: "API_KEY", Required: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.checkOpen(1)
	h.sleep()
	h.asleep = true
	// An older app, or another client, may put the value anywhere.
	answer := protocol.RuntimeRequestResolution{Decision: "submit", EnvValues: map[string]string{"API_KEY": secret, "savedKeys": "savedKeys", "N_" + secret: secret},
		Note: "It is " + secret + ".", Answers: map[string][]string{"q " + secret: {"or \"" + secret + "\""}}, SavedKeys: []string{secret}, RulePattern: secret}
	if res := h.resolve(created.ID, answer); strings.Contains(fmt.Sprintf("%+v", *res.Resolution), secret) {
		t.Error("the answer has the value")
	}
	h.awaitWake()
	h.checkOpen(0)
	if q := h.waiting(); len(q) != 1 || q[0].Text != `Your answer to "Key"` {
		t.Fatalf("waiting: %+v", q)
	}
	cards, err := h.cli.RequestList(t.Context(), protocol.RequestListParams{ThreadID: h.thread})
	if raw, _ := json.Marshal([]any{cards, h.cached(0), h.waiting()}); err != nil || bytes.Contains(raw, []byte(secret)) {
		t.Errorf("the lists have the value: %s %v", raw, err)
	}
	h.stopHub()
	noFileHas(t, h.dir, secret) // The events are in the database, too.
	h.start()
	h.checkOpen(1)
	noFileHas(t, h.dir, secret)
	if q := h.waiting(); len(q) != 0 {
		t.Fatalf("waiting after a restart: %+v", q)
	}

	h.restartPeer(true)
	h.resolve(created.ID, answer)
	h.awaitWake()
	h.wake()
	h.awaitArrived("API_KEY")
	if strings.Contains(h.arrived()[0], secret) {
		t.Error("the agent was told the value")
	}
	if got := h.saved(h.thread); got != secret {
		t.Errorf("the machine saved %q", got)
	}
	noFileHas(t, h.dir, secret)
	noFileHas(t, h.peer.Store().DataDir(), secret) // but for its vault
}

// The hub doesn't know what the card asks for.
func TestAnswerToAnUnknownCardStaysInMemory(t *testing.T) {
	t.Parallel()
	const secret = "made_up_value_2846"
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	h.sleep()
	h.resolve("req_unknown", protocol.RuntimeRequestResolution{Decision: "deny", Note: "Not " + secret})
	h.awaitWake()
	if q := h.waiting(); len(q) != 1 || q[0].Text != "Your answer" {
		t.Errorf("waiting: %+v", q)
	}
	h.stopHub()
	noFileHas(t, h.dir, secret)
}

// An answer is delivered, and its card answered again before the hub has
// forgotten the credentials of the first.
func TestCredentialsOfTheNextAnswerStay(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	card, err := h.cli.RequestCreate(t.Context(), protocol.RequestCreateParams{
		ThreadID: h.thread, Kind: protocol.RequestKindEnvRequest, Title: "Key", EnvFields: []protocol.EnvRequestField{{Key: "API_KEY", Required: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	h.checkOpen(1)
	h.sleep()
	answer := protocol.RuntimeRequestResolution{Decision: "submit", EnvValues: map[string]string{"API_KEY": "made-up"}}
	h.resolve(card.ID, answer)
	h.awaitWake()
	first := h.waiting()[0].ID
	if err := h.hub.Store().DeleteWaitingMessage(t.Context(), first); err != nil {
		t.Fatal(err)
	}
	h.resolve(card.ID, answer)
	h.hub.ForgetAnswer(first)
	h.wake()
	h.awaitArrived("API_KEY")
}

// Two cards on different threads get answers with the same command ID.
func TestCommandIDIsOfOneAnswer(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat)
	threads := []string{h.thread, h.createThread(t, "").ID}
	var cards []string
	for _, id := range threads {
		card, err := h.cli.RequestCreate(t.Context(), protocol.RequestCreateParams{
			ThreadID: id, Kind: protocol.RequestKindEnvRequest, Title: "Key", EnvFields: []protocol.EnvRequestField{{Key: "API_KEY", Required: true}},
		})
		if err != nil {
			t.Fatal(err)
		}
		cards = append(cards, card.ID)
	}
	h.list()
	h.sleep()
	answer := func(i int, value string) error {
		return h.cli.CallWithCommandID(t.Context(), protocol.MethodRequestResolve, "same", protocol.RequestResolveParams{ID: cards[i], ThreadID: threads[i],
			Resolution: protocol.RuntimeRequestResolution{Decision: "submit", EnvValues: map[string]string{"API_KEY": value}}}, nil)
	}
	if err := answer(0, "made-up-first"); err != nil {
		t.Fatal(err)
	}
	h.awaitWake()
	if err := answer(1, "made-up-second"); err == nil {
		t.Error("another card took the same command ID")
	}
	if err := answer(0, "made-up-first"); err != nil {
		t.Errorf("the same answer again: %v", err)
	}
	h.wake()
	h.awaitArrived("API_KEY")
	if got := h.saved(threads[0]); got != "made-up-first" {
		t.Errorf("the first card got %q", got)
	}
	if got := h.saved(threads[1]); got != "" {
		t.Errorf("the second card got %q", got)
	}
}

// The machine is online, and still has the card open.
func TestCardsWithAnAnswerThatWaits(t *testing.T) {
	t.Parallel()
	h := newSleepyHub(t, protocol.SandboxProviderBoat, asksToRun("make"))
	h.send(protocol.MessageSendParams{Text: "work"})
	waitUntil(t, "the card", func() bool { return len(h.open()) == 1 })
	card := h.open()[0]
	if err := h.hub.Store().AddWaitingMessage(t.Context(), store.WaitingMessage{
		HostID: h.hostID, Params: protocol.MessageSendParams{ThreadID: h.thread, CommandID: "c1"},
		Answer: &store.WaitingAnswer{RequestResolveParams: protocol.RequestResolveParams{ID: card.ID, ThreadID: h.thread, Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}}},
	}); err != nil {
		t.Fatal(err)
	}
	for _, thread := range []string{h.thread, ""} {
		for status, want := range map[protocol.RuntimeRequestStatus]int{protocol.RequestStatusResolved: 1, protocol.RequestStatusPending: 0, "": 1} {
			res, err := h.cli.RequestList(t.Context(), protocol.RequestListParams{ThreadID: thread, Status: status})
			if err != nil || len(res.Requests) != want || want == 1 && res.Requests[0].Status != protocol.RequestStatusResolved {
				t.Errorf("thread %q, status %q: %+v %v, want %d", thread, status, res, err, want)
			}
		}
	}
}

// saved returns the API_KEY that a thread has on the machine.
func (h *sleepyHub) saved(thread string) string {
	return secrets.New(secrets.Under(h.peer.Store().DataDir())).Values(thread)["API_KEY"]
}

func noFileHas(t *testing.T, dir, secret string) {
	t.Helper()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if d != nil && d.IsDir() && path == secrets.Under(dir) {
			return fs.SkipDir
		}
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		raw, err := os.ReadFile(path)
		if bytes.Contains(raw, []byte(secret)) {
			t.Errorf("%s has the credential", path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The answer to a secret question waits in the hub's memory, with those to the
// other questions of its card. After a restart of the hub the card is open.
func TestSecretAnswerWaitsInMemoryOnly(t *testing.T) {
	t.Parallel()
	const secret = "made_up_answer_6640"
	h := newSleepyHub(t, protocol.SandboxProviderBoat, provider.MockTurnScript{TextChunks: []string{"done"}, Requests: []provider.MockRequestScript{{
		ID: "ask", Kind: protocol.RequestKindClarify, Title: "Sign in", ToolName: "requestUserInput",
		Questions: []protocol.ClarifyQuestion{{ID: "who", Prompt: "Which user?", AllowOther: true}, {ID: "pass", Prompt: "Which password?", AllowOther: true, Secret: true}},
	}}})
	card := h.askAndSleep()
	answer := protocol.RuntimeRequestResolution{Decision: "confirm", Note: secret, Answers: map[string][]string{"who": {"ada"}, "pass": {secret}, secret: {secret}}}
	check := func(when string) {
		t.Helper()
		cards, err := h.cli.RequestList(t.Context(), protocol.RequestListParams{ThreadID: h.thread})
		if raw, _ := json.Marshal([]any{cards, h.cached(0), h.waiting()}); err != nil || bytes.Contains(raw, []byte(secret)) {
			t.Errorf("%s: the lists have the answer, or %v", when, err)
		}
		noFileHas(t, h.dir, secret)
		noFileHas(t, h.peer.Store().DataDir(), secret)
	}
	if res := h.resolve(card.ID, answer); strings.Contains(fmt.Sprintf("%+v", *res.Resolution), secret) {
		t.Error("the hub tells the answer")
	}
	h.awaitWake()
	h.checkOpen(0)
	if q := h.waiting(); len(q) != 1 || !strings.Contains(q[0].Text, protocol.AnswerHidden) {
		t.Errorf("waiting: %+v", q)
	}
	check("asleep")

	h.stopHub()
	noFileHas(t, h.dir, secret)
	h.start()
	h.checkOpen(1)
	if q := h.waiting(); len(q) != 0 {
		t.Fatalf("waiting after a restart: %+v", q)
	}

	h.resolve(card.ID, answer)
	h.awaitWake()
	h.wake()
	waitUntil(t, "the answer", func() bool { return len(h.resolutions()) == 1 })
	if raw, _ := json.Marshal(h.resolutions()[0].Resolution["answers"]); !bytes.Contains(raw, []byte(`"pass":["`+secret+`"]`)) || !bytes.Contains(raw, []byte(`"who":["ada"]`)) {
		t.Error("the agent didn't get the whole answer")
	}
	waitUntil(t, "the end of the wait", func() bool { return len(h.waiting()) == 0 })
	h.awaitTurnEnd()
	check("awake")

	h.stopHub()
	noFileHas(t, h.dir, secret)
}
