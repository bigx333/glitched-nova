package orchestrator

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// endAsItStarts has the daemon end while a session starts for what begin sends, and
// leaves r with the next one, which has recovered but not begun to work. It is killed,
// or shut down. What is in then runs before that, and, if it has two, during the shutdown.
func (r *cardRig) endAsItStarts(killed bool, begin func(), then ...func()) {
	r.t.Helper()
	r.endAsIt("starts", killed, begin, then...)
}

// endAsIt is endAsItStarts that can also end it as the session "sends": the run counts
// as running, but the agent doesn't have the turn yet.
func (r *cardRig) endAsIt(does string, killed bool, begin func(), then ...func()) {
	r.t.Helper()
	ctx := context.Background()
	dir := r.t.TempDir()
	starting, goOn := make(chan struct{}), make(chan struct{})
	var once sync.Once
	hold := func() { once.Do(func() { close(starting); <-goOn }) }
	if does == "tries again" { // With another session, see giveBack.
		sends := 0
		r.eng.atStart = func(step, _ string) {
			if step == "send" {
				if sends++; sends == 2 {
					hold()
				}
			}
		}
	} else if does == "sends" {
		r.eng.beforeTurnSent = func(*activeSession) { hold() }
	} else {
		r.eng.atStart = func(step, _ string) {
			if step == "session" {
				hold()
			}
		}
	}
	begin()
	select {
	case <-starting:
	case <-time.After(10 * time.Second):
		r.t.Fatal("no session starts")
	}
	if len(then) > 0 {
		then[0]()
	}
	if killed {
		copyStore(r.t, r.st, dir)
	}
	before := len(r.told())
	down := make(chan error)
	go func() { down <- r.eng.Shutdown(ctx) }()
	waitUntil(r.t, 5*time.Second, func() bool { return r.eng.closed.Load() }, "no shutdown")
	time.Sleep(50 * time.Millisecond) // The workers' context ends.
	if len(then) > 1 {
		then[1]()
	}
	close(goOn)
	if err := <-down; err != nil {
		r.t.Fatal(err)
	}
	if got := r.told(); len(got) != before {
		r.t.Fatalf("the agent got %q before the restart", got[before:])
	}
	if killed {
		st, err := store.Open(ctx, store.Options{DataDir: dir, JournalFlushInterval: 10 * time.Millisecond})
		if err != nil {
			r.t.Fatal(err)
		}
		r.t.Cleanup(func() { _ = st.Close() })
		r.st = st
	}
	caps := r.mock.Capabilities()
	r.mock = provider.NewMockAdapter()
	r.mock.SetCapabilities(caps)
	r.eng = newCardEngine(r.t, r.st, r.mock)
	if _, err := r.eng.RecoverOnBoot(ctx); err != nil {
		r.t.Fatal(err)
	}
}

// giveBack has the session fail after it took the turn with text, without a word.
func (r *cardRig) giveBack(text string) {
	r.t.Helper()
	waitUntil(r.t, 5*time.Second, func() bool { return slices.Contains(r.told(), text) }, "the session doesn't take it")
	if !r.eng.tryResumeFallback(r.eng.liveSession(r.th.ID), nil, "gone") {
		r.t.Fatal("it isn't tried again")
	}
}

func (r *cardRig) told() []string {
	turns, steers := r.received()
	return append(turns, steers...)
}

// gets checks that the agent was told each of want once, in this order, and never to
// continue.
func (r *cardRig) gets(want ...string) {
	r.t.Helper()
	all := func() string { return strings.Join(r.told(), "\n") }
	waitUntil(r.t, 10*time.Second, func() bool {
		return !slices.ContainsFunc(want, func(s string) bool { return !strings.Contains(all(), s) })
	}, "the agent doesn't get it")
	r.waitIdle()
	time.Sleep(150 * time.Millisecond) // For a second time.
	got, at := all(), -1
	for _, s := range want {
		i := strings.Index(got, s)
		if strings.Count(got, s) != 1 || i < at {
			r.t.Errorf("the agent got %q, want once and in order %q", r.told(), want)
		}
		at = i
	}
	if strings.Contains(got, protocol.ContinuePrompt) {
		r.t.Errorf("the agent was told to continue: %q", r.told())
	}
}

func (r *cardRig) send(text string, attachments ...string) {
	r.t.Helper()
	if _, err := r.eng.SendMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: text, AttachmentIDs: attachments, StartedBy: protocol.RunByUser}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *cardRig) notify(text string) {
	r.t.Helper()
	if _, err := r.eng.sendWithoutUserMessage(context.Background(), r.th.ID, text, nil, "auto", queuedMessageModeNotification); err != nil {
		r.t.Fatal(err)
	}
}

func (r *cardRig) edit(messageID, text string) {
	r.t.Helper()
	if _, err := r.eng.EditMessage(context.Background(), "", protocol.MessageEditParams{ThreadID: r.th.ID, MessageID: messageID, Text: text}); err != nil {
		r.t.Error(err)
	}
}

// getsOnly checks that the agent gets text and nothing else, also with the next message.
func (r *cardRig) getsOnly(text string) {
	r.t.Helper()
	r.gets(text)
	r.shows(text)
	r.send("thanks")
	r.gets(text, "thanks")
	if got := r.told(); !slices.Equal(got, []string{text, "thanks"}) {
		r.t.Errorf("the agent got %q", got)
	}
}

// goOn presses Continue.
func (r *cardRig) goOn() {
	r.t.Helper()
	ctx := context.Background()
	runs, err := r.st.ListRuns(ctx, r.th.ID)
	if err != nil || len(runs) == 0 {
		r.t.Fatalf("runs %+v, %v", runs, err)
	}
	cutOff := runs[len(runs)-1].ID
	for range 2 { // In two apps.
		if _, err := r.eng.SendMessage(ctx, protocol.ContinueID(cutOff), protocol.MessageSendParams{ThreadID: r.th.ID, Text: protocol.ContinuePrompt, AfterRun: cutOff, StartedBy: protocol.RunByUser}); err != nil {
			r.t.Fatal(err)
		}
	}
}

// cutOffLongAgo is as if Nova had been off for 13 hours.
func (r *cardRig) cutOffLongAgo() {
	r.t.Helper()
	if _, err := r.st.WriteTx(context.Background(), []sqlite.Statement{{SQL: `UPDATE runs SET completed_at = completed_at - ?`, Args: []any{int64(13 * time.Hour)}}}); err != nil {
		r.t.Fatal(err)
	}
}

// shows checks that the chat has the user's message text once, and nothing else of them.
func (r *cardRig) shows(texts ...string) {
	r.t.Helper()
	list, err := r.st.ListMessages(context.Background(), protocol.MessageListParams{ThreadID: r.th.ID, Limit: 50})
	if err != nil {
		r.t.Fatal(err)
	}
	var got []string
	for _, m := range list.Messages {
		if m.Role == protocol.RoleUser {
			got = append(got, m.Text)
		}
	}
	if !slices.Equal(got, texts) {
		r.t.Errorf("the chat shows %q, want %q", got, texts)
	}
}

// An agent that hadn't got its turn when Nova restarted gets what it was to get, not
// that it is to continue.
func TestRestartWhileASessionStartsSendsTheOriginal(t *testing.T) {
	for _, does := range []string{"starts", "sends"} {
		t.Run(does, func(t *testing.T) { testSendsTheOriginal(t, does) })
	}
}

func testSendsTheOriginal(t *testing.T, does string) {
	ctx := context.Background()
	for _, killed := range []bool{true, false} {
		how := map[bool]string{true: "killed", false: "shut down"}[killed]
		run := func(name string, test func(t *testing.T, r *cardRig)) {
			t.Run(name+", "+how, func(t *testing.T) {
				t.Parallel()
				test(t, newCardRig(t, false))
			})
		}
		run("message", func(t *testing.T, r *cardRig) {
			att, err := r.st.CreateAttachment(ctx, protocol.Attachment{ID: "att", ThreadID: r.th.ID, Filename: "shot.png", MimeType: "image/png"})
			if err != nil {
				t.Fatal(err)
			}
			r.endAsIt(does, killed, func() { r.send("fix it", att.ID) })
			r.eng.StartEffectWorkers(ctx)
			r.gets("fix it")
			r.shows("fix it")
			if turn := r.mock.Sessions()[0].SentTurns()[0]; len(turn.Attachments) != 1 || turn.Text != "fix it" {
				t.Errorf("the agent got %+v", turn)
			}
		})
		run("message, twice", func(t *testing.T, r *cardRig) {
			r.endAsIt(does, killed, func() { r.send("fix it") })
			r.endAsIt(does, killed, func() { r.eng.StartEffectWorkers(ctx) })
			r.eng.StartEffectWorkers(ctx)
			time.Sleep(200 * time.Millisecond)
			if got := r.told(); len(got) != 0 {
				t.Fatalf("it went on a second time by itself: %q", got)
			}
			r.goOn()
			r.gets("fix it")
			r.shows("fix it")
		})
		run("message, tried again, then another", func(t *testing.T, r *cardRig) {
			r.endAsIt(does, killed, func() { r.send("fix it") })
			list, err := r.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: r.th.ID, Limit: 50})
			if err != nil {
				t.Fatal(err)
			}
			r.endAsIt(does, killed, func() {
				if _, err := r.eng.RetryMessage(ctx, "", protocol.MessageRetryParams{ThreadID: r.th.ID, MessageID: list.Messages[0].ID}); err != nil {
					t.Error(err)
				}
				r.eng.StartEffectWorkers(ctx)
			})
			r.send("and test it")
			r.eng.StartEffectWorkers(ctx)
			r.gets("fix it", "and test it")
			r.shows("fix it", "and test it")
		})
		run("message, then another", func(t *testing.T, r *cardRig) {
			r.endAsIt(does, killed, func() { r.send("fix it") })
			r.send("and test it")
			r.eng.StartEffectWorkers(ctx)
			r.gets("fix it", "and test it")
			r.shows("fix it", "and test it")
			r.send("thanks")
			r.gets("fix it", "and test it", "thanks")
		})
		run("message, then a report", func(t *testing.T, r *cardRig) {
			r.endAsIt(does, killed, func() { r.send("fix it") })
			r.notify("the crew is done")
			r.eng.StartEffectWorkers(ctx)
			r.gets("fix it", "the crew is done")
			r.shows("fix it")
		})
		run("notification", func(t *testing.T, r *cardRig) {
			r.endAsIt(does, killed, func() { r.notify("the crew is done") })
			r.eng.StartEffectWorkers(ctx)
			r.gets("the crew is done")
			r.shows()
			r.send("thanks")
			r.gets("the crew is done", "thanks")
		})
		run("report, then another, which starts as well", func(t *testing.T, r *cardRig) {
			r.endAsIt(does, killed, func() { r.notify("the first is done") })
			r.endAsIt(does, killed, func() { r.notify("the second is done"); r.eng.StartEffectWorkers(ctx) })
			r.eng.StartEffectWorkers(ctx)
			r.gets("the first is done", "the second is done")
			r.send("thanks")
			r.gets("the first is done", "the second is done", "thanks")
		})
		run("notification, then a message, then another", func(t *testing.T, r *cardRig) {
			r.endAsIt(does, killed, func() { r.notify("the crew is done") })
			r.send("go on")
			r.eng.StartEffectWorkers(ctx)
			r.gets("the crew is done", "go on")
			r.send("thanks")
			r.gets("the crew is done", "go on", "thanks")
		})
		run("notification, twice", func(t *testing.T, r *cardRig) {
			r.endAsIt(does, killed, func() { r.notify("the crew is done") })
			r.endAsIt(does, killed, func() { r.eng.StartEffectWorkers(ctx) })
			r.send("go on")
			r.eng.StartEffectWorkers(ctx)
			r.gets("the crew is done", "go on")
			r.shows("go on")
		})
		run("answer", func(t *testing.T, r *cardRig) {
			card := r.card(protocol.RequestKindClarify, false)
			r.endAsIt(does, killed, func() { r.answer(card.ID) })
			r.eng.StartEffectWorkers(ctx)
			r.gets(cardAnswer)
			r.waitState(card.ID, store.AnswerDelivered)
		})
		run("answer, then a message", func(t *testing.T, r *cardRig) {
			card := r.card(protocol.RequestKindClarify, false)
			r.endAsIt(does, killed, func() { r.answer(card.ID) })
			r.send("go on")
			r.eng.StartEffectWorkers(ctx)
			r.gets(cardAnswer)
			r.gets("go on")
			r.waitState(card.ID, store.AnswerDelivered)
		})
		run("message with an answer", func(t *testing.T, r *cardRig) {
			card := r.card(protocol.RequestKindClarify, false)
			r.endAsIt(does, killed, func() { r.send("fix it") }, func() { r.answer(card.ID) })
			r.eng.StartEffectWorkers(ctx)
			r.gets("fix it", cardAnswer)
			r.waitState(card.ID, store.AnswerDelivered)
		})
		run("message, and one more before it goes out", func(t *testing.T, r *cardRig) {
			r.endAsIt(does, killed, func() { r.send("fix it") }, func() { r.send("and test it") })
			r.eng.StartEffectWorkers(ctx)
			r.gets("fix it", "and test it")
			r.shows("fix it", "and test it")
		})
		run("answer, continued by the user first", func(t *testing.T, r *cardRig) {
			card := r.card(protocol.RequestKindClarify, false)
			r.endAsIt(does, killed, func() { r.answer(card.ID) })
			r.goOn()
			r.eng.StartEffectWorkers(ctx)
			r.gets(cardAnswer)
			r.waitState(card.ID, store.AnswerDelivered)
		})
		run("old message", func(t *testing.T, r *cardRig) {
			r.endAsIt(does, killed, func() { r.send("fix it") })
			r.cutOffLongAgo()
			r.eng.StartEffectWorkers(ctx)
			time.Sleep(200 * time.Millisecond)
			if got := r.told(); len(got) != 0 {
				t.Fatalf("it went out by itself: %q", got)
			}
			r.shows("fix it")
			if th, err := r.st.GetThread(ctx, r.th.ID); err != nil || th.LastRunCutOff == "" || !th.LastRunUnsent {
				t.Fatalf("no Continue: %+v, %v", th, err)
			}
			r.goOn()
			r.gets("fix it")
			r.shows("fix it")
		})
		run("old message, then a report", func(t *testing.T, r *cardRig) {
			r.endAsIt(does, killed, func() { r.send("fix it") })
			r.cutOffLongAgo()
			r.notify("the crew is done")
			r.eng.StartEffectWorkers(ctx)
			r.gets("the crew is done")
			if got := r.told(); strings.Contains(got[0], "fix it") {
				t.Errorf("the old message went out by itself: %q", got)
			}
			r.shows("fix it")
			r.send("and test it")
			r.gets("the crew is done", "fix it", "and test it")
		})
		run("old message, then another", func(t *testing.T, r *cardRig) {
			r.endAsIt(does, killed, func() { r.send("fix it") })
			r.cutOffLongAgo()
			r.eng.StartEffectWorkers(ctx)
			r.send("and test it")
			r.gets("fix it", "and test it")
		})
		run("answer, then edited", func(t *testing.T, r *cardRig) {
			card := r.card(protocol.RequestKindClarify, false)
			r.endAsIt(does, killed, func() { r.answer(card.ID) })
			r.edit(protocol.AnswerMessageID(card.ID), "leave it")
			r.eng.StartEffectWorkers(ctx)
			r.getsOnly("leave it")
		})
		run("answer, then edited as its turn starts, and restarted", func(t *testing.T, r *cardRig) {
			card := r.card(protocol.RequestKindClarify, false)
			r.endAsIt(does, killed, func() { r.answer(card.ID) })
			r.endAsIt(does, killed, func() {
				r.edit(protocol.AnswerMessageID(card.ID), "leave it")
				r.eng.StartEffectWorkers(ctx)
			})
			r.eng.StartEffectWorkers(ctx)
			r.getsOnly("leave it")
		})
		run("answer, sent again with Retry", func(t *testing.T, r *cardRig) {
			card := r.card(protocol.RequestKindClarify, false)
			r.endAsIt(does, killed, func() { r.answer(card.ID) })
			if _, err := r.eng.RetryMessage(ctx, "", protocol.MessageRetryParams{ThreadID: r.th.ID, MessageID: protocol.AnswerMessageID(card.ID)}); err != nil {
				t.Fatal(err)
			}
			r.eng.StartEffectWorkers(ctx)
			r.gets(cardAnswer)
			r.shows(cardAnswer)
			r.waitState(card.ID, store.AnswerDelivered)
		})
		run("message and report, and the next turn fails as well", func(t *testing.T, r *cardRig) {
			r.endAsIt(does, killed, func() { r.send("fix it") })
			r.endAsIt(does, killed, func() { r.notify("the crew is done"); r.eng.StartEffectWorkers(ctx) })
			var works atomic.Bool
			r.eng.atStart = func(step, _ string) {
				if step == "send" && !works.Load() { // It has taken them along.
					_ = r.eng.liveSession(r.th.ID).session.Close()
				}
			}
			r.send("and test it")
			r.eng.StartEffectWorkers(ctx)
			waitUntil(t, 5*time.Second, func() bool {
				th, err := r.st.GetThread(ctx, r.th.ID)
				return err == nil && (th.LastRunStatus == protocol.RunStatusFailed || th.LastRunStatus == protocol.RunStatusAborted && th.LastRunCutOff == "" && !th.ContinuesSoon)
			}, "the turn didn't fail")
			if got := r.told(); len(got) != 0 {
				t.Fatalf("the agent got %q", got)
			}
			works.Store(true)
			r.send("thanks")
			r.gets("fix it", "the crew is done", "thanks")
			r.send("bye")
			r.gets("fix it", "the crew is done", "thanks", "bye")
		})
		run("stopped message", func(t *testing.T, r *cardRig) {
			r.endAsIt(does, killed, func() { r.send("fix it") }, func() {
				if err := r.eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: r.th.ID}); err != nil {
					t.Fatal(err)
				}
			})
			r.eng.StartEffectWorkers(ctx)
			r.send("something else")
			r.gets("something else")
			if got := r.told(); strings.Contains(got[0], "fix it") {
				t.Errorf("the agent got the stopped message: %q", got)
			}
		})
	}
}

// A session that took the turn and then couldn't resume the conversation hasn't got it.
func TestRestartWhileATurnIsTriedAgainSendsTheOriginal(t *testing.T) {
	for _, killed := range []bool{true, false} {
		for name, send := range map[string]func(*cardRig, string){
			"message": func(r *cardRig, text string) { r.send(text) },
			"report":  (*cardRig).notify,
		} {
			t.Run(fmt.Sprintf("%s, killed %v", name, killed), func(t *testing.T) {
				r := newCardRig(t, false)
				r.send("hello")
				r.gets("hello")
				r.restart()
				r.mock.SetScripts(provider.MockTurnScript{WaitUntilStopped: true})
				r.endAsIt("tries again", killed, func() { send(r, "fix it"); r.giveBack("fix it") })
				r.eng.StartEffectWorkers(context.Background())
				r.gets("fix it")
			})
		}
	}
}

// It counts without a restart too.
func TestEditingAnAnswerBeforeTheAgentHasIt(t *testing.T) {
	r := newCardRig(t, false)
	card := r.card(protocol.RequestKindClarify, false)
	starting, goOn := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.eng.atStart = func(step, _ string) {
		if step == "session" {
			once.Do(func() { close(starting); <-goOn })
		}
	}
	r.answer(card.ID)
	<-starting
	edited := make(chan struct{})
	go func() {
		defer close(edited)
		r.edit(protocol.AnswerMessageID(card.ID), "leave it")
	}()
	time.Sleep(50 * time.Millisecond)
	close(goOn)
	<-edited
	r.getsOnly("leave it")
}

// An edit while the agent takes a steered answer doesn't bring that answer again.
func TestEditingASteeredAnswer(t *testing.T) {
	for _, restarts := range []bool{false, true} {
		t.Run(fmt.Sprintf("restarts %v", restarts), func(t *testing.T) {
			r := newCardRig(t, true, provider.MockTurnScript{WaitUntilStopped: true})
			r.start()
			card := r.card(protocol.RequestKindClarify, false)
			r.mock.SetScripts()
			r.answer(card.ID)
			waitUntil(t, 5*time.Second, func() bool { _, steers := r.received(); return len(steers) == 1 }, "the answer isn't steered")
			if _, err := r.st.WriteTx(t.Context(), []sqlite.Statement{store.AnswerSentProjection(card.ID, "steer")}); err != nil { // As if not confirmed yet.
				t.Fatal(err)
			}
			r.edit(protocol.AnswerMessageID(card.ID), "leave it")
			all := func() string { return strings.Join(r.told(), "\n") }
			waitUntil(t, 5*time.Second, func() bool { return strings.Contains(all(), "leave it") }, "the edited answer isn't sent")
			once := 1
			if restarts {
				r.waitIdle()
				r.restart()
				once = 0 // The new mock has recorded nothing of it.
			}
			r.send("thanks")
			waitUntil(t, 5*time.Second, func() bool { return strings.Contains(all(), "thanks") }, "the next message isn't sent")
			r.waitIdle()
			if n := strings.Count(all(), cardAnswer); n != once {
				t.Errorf("the agent got the old answer %d times, want %d: %q", n, once, r.told())
			}
		})
	}
}

// open checks which cards wait for the user, in the store and for the thread.
func (r *cardRig) open(want ...string) {
	r.t.Helper()
	ctx := context.Background()
	reqs, err := r.st.ListRuntimeRequests(ctx, protocol.RequestListParams{ThreadID: r.th.ID, Status: protocol.RequestStatusPending})
	if err != nil {
		r.t.Fatal(err)
	}
	var got []string
	for _, req := range reqs {
		got = append(got, req.ID)
		if req.Resolution != nil || req.ResolvedAt != nil {
			r.t.Errorf("an open card has an answer: %+v", req)
		}
	}
	th, err := r.st.GetThread(ctx, r.th.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	if !slices.Equal(got, want) || th.NeedsAttention != (len(want) > 0) || (th.Status == protocol.ThreadStatusWaiting) != (len(want) > 0) {
		r.t.Errorf("open cards %q, want %q; the thread is %s, needs the user: %v", got, want, th.Status, th.NeedsAttention)
	}
}

// An edit ends the turn that runs before it opens a card, so the agent can't confirm the
// answer after that.
func TestEditingWhileTheAgentHasAnUnconfirmedAnswer(t *testing.T) {
	ctx := context.Background()
	r := newCardRig(t, true, provider.MockTurnScript{WaitUntilStopped: true})
	r.start()
	msgs, err := r.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: r.th.ID, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	card := r.card(protocol.RequestKindClarify, false)
	r.mock.SetScripts()
	r.answer(card.ID)
	r.waitState(card.ID, store.AnswerDelivered)
	run := r.eng.activeRun(r.th.ID)
	if _, err := r.st.WriteTx(ctx, []sqlite.Statement{store.AnswerSentProjection(card.ID, run)}); err != nil { // As if not confirmed yet.
		t.Fatal(err)
	}
	r.edit(msgs.Messages[0].ID, "other work")
	waitUntil(t, 5*time.Second, func() bool { return slices.Contains(r.told(), "other work") }, "the edited message isn't sent")
	r.waitIdle()
	r.open(card.ID)
	old, err := r.st.GetRun(ctx, run)
	if err != nil {
		t.Fatal(err)
	}
	list, err := r.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: r.th.ID, Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if edited := list.Messages[0]; old.CompletedAt == nil || old.CompletedAt.After(edited.CreatedAt) {
		t.Errorf("the turn ended at %v, after the edit at %v", old.CompletedAt, edited.CreatedAt)
	}
}

// An answer that leaves the chat before the agent has it opens its card again.
func TestAnUnsentAnswerThatLeavesTheChatOpensItsCard(t *testing.T) {
	ctx := context.Background()
	// The user answers two cards, and Nova ends before the agent has either.
	begin := func(t *testing.T, kind protocol.RuntimeRequestKind) (r *cardRig, a, b protocol.RuntimeRequest) {
		r = newCardRig(t, false)
		a, b = r.card(protocol.RequestKindClarify, false), r.card(kind, false)
		r.endAsItStarts(true, func() {
			r.answer(a.ID)
			if _, err := r.st.WriteTx(ctx, []sqlite.Statement{
				{SQL: `UPDATE runtime_requests SET status = 'resolved', resolution_json = '{"decision":"allow","note":"about b"}', resolved_at = 1, answer_state = 'owed' WHERE id = ?`, Args: []any{b.ID}},
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := r.st.CreateMessage(ctx, protocol.Message{ID: protocol.AnswerMessageID(b.ID), ThreadID: r.th.ID, Role: protocol.RoleUser, Text: "about b"}); err != nil {
				t.Fatal(err)
			}
		})
		return r, a, b
	}
	version := func(r *cardRig, a protocol.RuntimeRequest, n int) {
		r.t.Helper()
		if _, err := r.eng.SwitchMessageVersion(ctx, protocol.MessageSwitchVersionParams{ThreadID: r.th.ID, MessageID: protocol.AnswerMessageID(a.ID), Version: n}); err != nil {
			r.t.Fatal(err)
		}
	}
	again := protocol.RuntimeRequestResolution{Decision: "confirm", Note: "not that one"}

	t.Run("answered again", func(t *testing.T) {
		r, a, b := begin(t, protocol.RequestKindClarify)
		r.edit(protocol.AnswerMessageID(a.ID), "leave it")
		r.eng.StartEffectWorkers(ctx)
		r.gets("leave it")
		r.shows("leave it")
		r.open(b.ID)
		r.restart()
		r.open(b.ID)
		r.resolve(b.ID, again)
		r.gets("not that one")
		r.open()
		r.waitState(b.ID, store.AnswerDelivered)
		if got := strings.Join(r.told(), "\n"); strings.Contains(got, "about b") {
			t.Errorf("the agent got the old answer: %q", got)
		}
		version(r, a, 1) // The old chat still has the old answer.
		if msg, err := r.st.GetMessage(ctx, protocol.AnswerMessageID(b.ID)); err != nil || !strings.Contains(msg.Text, "not that one") {
			t.Errorf("the message of the new answer: %+v, %v", msg, err)
		}
		r.shows(cardAnswer, "about b")
		r.open()
	})
	t.Run("dismissed", func(t *testing.T) {
		r, a, b := begin(t, protocol.RequestKindClarify)
		r.edit(protocol.AnswerMessageID(a.ID), "leave it")
		r.eng.StartEffectWorkers(ctx)
		r.gets("leave it")
		r.resolve(b.ID, protocol.RuntimeRequestResolution{Decision: "dismiss"})
		r.open()
		r.send("thanks")
		r.gets("leave it", "The user dismissed your card", "thanks")
	})
	t.Run("comes back", func(t *testing.T) {
		r, a, b := begin(t, protocol.RequestKindClarify)
		r.edit(protocol.AnswerMessageID(a.ID), "leave it")
		r.eng.StartEffectWorkers(ctx)
		r.gets("leave it")
		version(r, a, 1)
		r.shows(cardAnswer, "about b")
		r.open()
		if rows, err := r.st.ReadQuery(ctx, `SELECT answer_via FROM runtime_requests WHERE id = ?`, b.ID); err != nil || fmt.Sprint(rows.Values) != "[[]]" {
			t.Errorf("the answer still names what had sent it: %q, %v", rows.Values, err)
		}
		version(r, a, 2)
		r.open(b.ID)
		version(r, a, 1)
		r.restart() // It doesn't start a turn for what the user switched back to.
		time.Sleep(150 * time.Millisecond)
		if got := r.told(); len(got) > 0 {
			t.Errorf("the agent got %q by itself", got)
		}
		r.send("thanks")
		r.gets(cardAnswer, "about b", "thanks")
		r.open()
	})
	t.Run("dismissed by another client", func(t *testing.T) {
		r, a, b := begin(t, protocol.RequestKindClarify)
		r.edit(protocol.AnswerMessageID(a.ID), "leave it")
		r.eng.StartEffectWorkers(ctx)
		r.gets("leave it")
		if got, err := r.eng.DismissRequest(ctx, "", b.ID); err != nil || got.Resolution != nil {
			t.Fatalf("dismissed: %+v, %v", got, err)
		}
		r.open()
		version(r, a, 1)
		r.send("thanks")
		r.gets("leave it", cardAnswer, "The user dismissed your card", "thanks")
		if got := strings.Join(r.told(), "\n"); strings.Contains(got, "about b") {
			t.Errorf("the agent got the old answer: %q", got)
		}
	})
	t.Run("credentials, and a restart", func(t *testing.T) {
		r, a, b := begin(t, protocol.RequestKindEnvRequest)
		r.edit(protocol.AnswerMessageID(a.ID), "leave it")
		r.eng.StartEffectWorkers(ctx)
		r.gets("leave it")
		r.restart()
		r.open(b.ID)
		version(r, a, 1)
		r.open()
		r.send("thanks")
		r.gets(cardAnswer, "The user answered your credentials request", "thanks")
	})
	t.Run("comes back as its edited version", func(t *testing.T) {
		r := newCardRig(t, false)
		r.send("hello")
		r.gets("hello")
		list, err := r.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: r.th.ID, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		hello := list.Messages[0].ID
		a := r.card(protocol.RequestKindClarify, false)
		r.endAsItStarts(true, func() { r.answer(a.ID) })
		r.edit(protocol.AnswerMessageID(a.ID), "leave it")
		r.eng.StartEffectWorkers(ctx)
		r.gets("leave it")
		version(r, a, 1)
		r.edit(hello, "hi")
		r.gets("leave it", "hi")
		r.open(a.ID)
		if _, err := r.eng.SwitchMessageVersion(ctx, protocol.MessageSwitchVersionParams{ThreadID: r.th.ID, MessageID: hello, Version: 1}); err != nil {
			t.Fatal(err)
		}
		r.shows("hello", "leave it")
		r.open()
	})
	t.Run("nobody waits for it", func(t *testing.T) {
		r, a, b := begin(t, protocol.RequestKindPermission)
		r.edit(protocol.AnswerMessageID(a.ID), "leave it")
		r.eng.StartEffectWorkers(ctx)
		r.gets("leave it")
		r.open()
		list, err := r.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: r.th.ID, Limit: 50})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(list.Messages, func(m protocol.Message) bool {
			return protocol.IsNotice(m) && strings.Contains(m.Text, b.Title) && strings.Contains(m.Text, "didn't reach the agent")
		}) {
			t.Errorf("the chat doesn't say it: %+v", list.Messages)
		}
	})
	t.Run("retried in an app that still shows it", func(t *testing.T) {
		r, a, b := begin(t, protocol.RequestKindClarify)
		r.edit(protocol.AnswerMessageID(a.ID), "leave it")
		r.eng.StartEffectWorkers(ctx)
		r.gets("leave it")
		if _, err := r.eng.RetryMessage(ctx, "", protocol.MessageRetryParams{ThreadID: r.th.ID, MessageID: protocol.AnswerMessageID(b.ID)}); err != nil {
			t.Fatal(err)
		}
		r.gets("leave it", "about b")
		r.shows("leave it", "about b") // As a message of its own.
		r.open(b.ID)
	})
}

// What the user does with a message that no agent got counts, not what it was.
func TestChangingAMessageThatWasNeverSent(t *testing.T) {
	ctx := context.Background()
	start := func(t *testing.T) (*cardRig, protocol.Message) {
		r := newCardRig(t, false)
		if _, err := r.st.CreateAttachment(ctx, protocol.Attachment{ID: "att", ThreadID: r.th.ID, Filename: "shot.png", MimeType: "image/png"}); err != nil {
			t.Fatal(err)
		}
		r.endAsItStarts(true, func() { r.send("fix it", "att") })
		list, err := r.st.ListMessages(ctx, protocol.MessageListParams{ThreadID: r.th.ID, Limit: 50})
		if err != nil || len(list.Messages) == 0 || list.Messages[0].Role != protocol.RoleUser {
			t.Fatalf("messages %+v, %v", list.Messages, err)
		}
		return r, list.Messages[0]
	}
	once := func(t *testing.T, r *cardRig, text string) {
		t.Helper()
		r.eng.StartEffectWorkers(ctx)
		r.gets(text)
		r.shows(text)
		if turn := r.mock.Sessions()[0].SentTurns()[0]; turn.Text != text || len(turn.Attachments) != 1 {
			t.Errorf("the agent got %+v", turn)
		}
	}
	t.Run("edit", func(t *testing.T) {
		r, msg := start(t)
		if _, err := r.eng.EditMessage(ctx, "", protocol.MessageEditParams{ThreadID: r.th.ID, MessageID: msg.ID, Text: "leave it"}); err != nil {
			t.Fatal(err)
		}
		once(t, r, "leave it")
	})
	t.Run("retry", func(t *testing.T) {
		r, msg := start(t)
		retry := func() {
			t.Helper()
			if _, err := r.eng.RetryMessage(ctx, "", protocol.MessageRetryParams{ThreadID: r.th.ID, MessageID: msg.ID}); err != nil {
				t.Fatal(err)
			}
		}
		retry()
		once(t, r, "fix it")
		retry()
		waitUntil(t, 10*time.Second, func() bool { return len(r.told()) == 2 }, "no retry of a message that was sent")
		r.waitIdle()
		r.shows("fix it", "fix it")
	})
}

// A message stays limited to the access it was sent with.
func TestRestartWhileASessionStartsKeepsTheAccess(t *testing.T) {
	ctx := context.Background()
	for name, then := range map[string]func(r *cardRig){
		"by itself":      func(*cardRig) {},
		"by the user":    (*cardRig).goOn,
		"with a message": func(r *cardRig) { r.send("and test it") },
		"with a report":  func(r *cardRig) { r.notify("the crew is done") },
	} {
		t.Run(name, func(t *testing.T) {
			r := newCardRig(t, false)
			full := protocol.PermissionFullAccess
			if _, err := r.st.UpdateThread(ctx, protocol.ThreadUpdateParams{ID: r.th.ID, PermissionMode: &full}); err != nil {
				t.Fatal(err)
			}
			r.endAsItStarts(true, func() { // As out of the queue.
				if _, err := r.eng.SendMessage(ctx, "", protocol.MessageSendParams{ThreadID: r.th.ID, Text: "fix it", FromQueue: "q", ProviderID: r.th.ProviderID, ModelID: "mock-slow", PermissionMode: protocol.PermissionPlan, StartedBy: protocol.RunByUser}); err != nil {
					t.Fatal(err)
				}
			})
			then(r)
			r.eng.StartEffectWorkers(ctx)
			r.gets("fix it")
			runs, err := r.st.ListRuns(ctx, r.th.ID)
			if err != nil || len(runs) != 2 || name == "by itself" && runs[1].ModelID != "mock-slow" {
				t.Fatalf("runs %+v, %v", runs, err)
			}
			if mode := r.mock.Sessions()[0].Request().PermissionMode; mode != protocol.PermissionPlan {
				t.Errorf("it went out with %s", mode)
			}
			r.send("thanks")
			r.gets("thanks")
			th, err := r.st.GetThread(ctx, r.th.ID)
			if sessions := r.mock.Sessions(); err != nil || th.PermissionMode != full || sessions[len(sessions)-1].Request().PermissionMode != full {
				t.Errorf("the next turn has less too: %+v, %v", th, err)
			}
		})
	}
}

// No start follows a close for good, so that ends the run.
func TestDeletionWhileASessionStarts(t *testing.T) {
	r := newCardRig(t, false)
	starting, goOn := make(chan struct{}), make(chan struct{})
	r.eng.atStart = func(step, _ string) {
		if step == "session" {
			close(starting)
			<-goOn
		}
	}
	r.send("fix it")
	<-starting
	go func() {
		for !r.eng.closed.Load() {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		close(goOn)
	}()
	interrupted, err := closeForDeletion(r.eng)
	if err != nil || len(interrupted) != 1 {
		t.Fatalf("interrupted %+v, %v", interrupted, err)
	}
	if runs, err := r.st.ListRuns(context.Background(), r.th.ID); err != nil || len(runs) != 1 || runs[0].Status != protocol.RunStatusInterrupted {
		t.Errorf("runs %+v, %v", runs, err)
	}
}

// A Stop also covers what the stopped turn was to take along.
func TestStopCoversWhatWasNeverSentBefore(t *testing.T) {
	t.Run("alone", func(t *testing.T) { testStopCovers(t, false) })
	t.Run("the PR Autopilot needs the user", func(t *testing.T) { testStopCovers(t, true) })
}

func testStopCovers(t *testing.T, autopilot bool) {
	r := newCardRig(t, false)
	ctx := context.Background()
	if autopilot {
		if _, err := r.st.UpdatePRAutopilot(ctx, r.th.ID, time.Now(), func(a *protocol.PRAutopilot) error {
			a.NeedsUser, a.PRNumber, a.RepoFullName = true, 1, "o/r"
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	r.endAsItStarts(true, func() { r.send("fix it") })
	starting, goOn := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.eng.atStart = func(step, _ string) {
		if step == "session" {
			once.Do(func() { close(starting); <-goOn })
		}
	}
	r.send("and test it")
	r.eng.StartEffectWorkers(ctx)
	<-starting
	if err := r.eng.StopThread(ctx, "", protocol.ThreadStopParams{ThreadID: r.th.ID}); err != nil {
		t.Fatal(err)
	}
	close(goOn)
	r.waitIdle()
	r.send("something else")
	r.gets("something else")
	if got := r.told(); len(got) != 1 || got[0] != "something else" {
		t.Errorf("the agent got %q", got)
	}
}

// A Stop that comes while Nova shuts down counts: the message doesn't go out later.
func TestStopDuringAShutdownHoldsAfterIt(t *testing.T) {
	r := newCardRig(t, false)
	r.endAsItStarts(false, func() { r.send("fix it") }, func() {}, func() {
		if err := r.eng.StopThread(context.Background(), "", protocol.ThreadStopParams{ThreadID: r.th.ID}); err != nil {
			t.Fatal(err)
		}
	})
	r.eng.StartEffectWorkers(context.Background())
	time.Sleep(200 * time.Millisecond)
	runs, err := r.st.ListRuns(context.Background(), r.th.ID)
	if got := r.told(); err != nil || len(got) != 0 || len(runs) != 1 || runs[0].Status != protocol.RunStatusInterrupted {
		t.Fatalf("the agent got %q; runs %+v, %v", got, runs, err)
	}
	r.send("something else")
	r.gets("something else")
	if got := r.told(); strings.Contains(got[0], "fix it") {
		t.Errorf("the agent got the stopped message: %q", got)
	}
}

// Crew news stays unread until an agent has it, so nobody may send it a second time.
func TestRestartWhileASessionStartsTellsCrewNewsOnce(t *testing.T) {
	t.Run("by itself", func(t *testing.T) { testNewsOnce(t, false) })
	t.Run("after a message", func(t *testing.T) { testNewsOnce(t, true) })
}

func testNewsOnce(t *testing.T, message bool) {
	w := newNewsWorld(t)
	starting, goOn := make(chan struct{}), make(chan struct{})
	var once sync.Once
	w.eng.atStart = func(step, _ string) {
		if step == "session" {
			once.Do(func() { close(starting); <-goOn })
		}
	}
	w.end("run1", protocol.RunStatusFailed, "out of memory")
	select {
	case <-starting:
	case <-time.After(10 * time.Second):
		t.Fatal("no session starts")
	}
	down := make(chan error)
	go func() { down <- w.eng.Shutdown(context.Background()) }()
	waitUntil(t, 5*time.Second, func() bool { return w.eng.closed.Load() }, "no shutdown")
	time.Sleep(50 * time.Millisecond)
	close(goOn)
	if err := <-down; err != nil {
		t.Fatal(err)
	}
	if w.unread() != 1 {
		t.Fatal("it counts as read")
	}
	r := &cardRig{t: t, st: w.st, mock: provider.NewMockAdapter(), th: w.captain}
	r.eng = newCardEngine(t, r.st, r.mock)
	w.eng, w.mock = r.eng, r.mock
	r.eng.EnableCaptainReactor().SetCoalesceWindow(5 * time.Millisecond)
	if _, err := r.eng.RecoverOnBoot(context.Background()); err != nil {
		t.Fatal(err)
	}
	if message {
		r.send("go on")
	}
	r.eng.StartEffectWorkers(context.Background())
	waitUntil(t, 10*time.Second, func() bool { return len(r.told()) > 0 }, "the turn doesn't go on")
	waitUntil(t, 10*time.Second, func() bool {
		_ = w.eng.TellCrewNews(t.Context(), w.captain.ID) // As the server does every few seconds.
		return w.unread() == 0
	}, "it stays unread")
	r.gets("out of memory")
}
