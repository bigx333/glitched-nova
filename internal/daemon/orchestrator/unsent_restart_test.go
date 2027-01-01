package orchestrator

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// endAsItStarts has the daemon end while a session starts for what begin sends, and
// leaves r with the next one, which has recovered but not begun to work. It is killed,
// or shut down. during runs before that.
func (r *cardRig) endAsItStarts(killed bool, begin func(), during ...func()) {
	r.t.Helper()
	ctx := context.Background()
	dir := r.t.TempDir()
	starting, goOn := make(chan struct{}), make(chan struct{})
	var once sync.Once
	r.eng.atStart = func(step, _ string) {
		if step == "session" {
			once.Do(func() { close(starting); <-goOn })
		}
	}
	begin()
	select {
	case <-starting:
	case <-time.After(10 * time.Second):
		r.t.Fatal("no session starts")
	}
	for _, do := range during {
		do()
	}
	if killed {
		copyStore(r.t, r.st, dir)
	}
	before := len(r.told())
	down := make(chan error)
	go func() { down <- r.eng.Shutdown(ctx) }()
	waitUntil(r.t, 5*time.Second, func() bool { return r.eng.closed.Load() }, "no shutdown")
	time.Sleep(50 * time.Millisecond) // The workers' context ends.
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
	r.mock = provider.NewMockAdapter()
	r.eng = newCardEngine(r.t, r.st, r.mock)
	if _, err := r.eng.RecoverOnBoot(ctx); err != nil {
		r.t.Fatal(err)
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
			r.endAsItStarts(killed, func() { r.send("fix it", att.ID) })
			r.eng.StartEffectWorkers(ctx)
			r.gets("fix it")
			r.shows("fix it")
			if turn := r.mock.Sessions()[0].SentTurns()[0]; len(turn.Attachments) != 1 || turn.Text != "fix it" {
				t.Errorf("the agent got %+v", turn)
			}
		})
		run("message, twice", func(t *testing.T, r *cardRig) {
			r.endAsItStarts(killed, func() { r.send("fix it") })
			r.endAsItStarts(killed, func() { r.eng.StartEffectWorkers(ctx) })
			r.eng.StartEffectWorkers(ctx)
			time.Sleep(200 * time.Millisecond)
			if got := r.told(); len(got) != 0 {
				t.Fatalf("it went on a second time by itself: %q", got)
			}
			th, err := r.st.GetThread(ctx, r.th.ID)
			if err != nil || th.LastRunCutOff == "" {
				t.Fatalf("no Continue: %+v, %v", th, err)
			}
			for range 2 { // Two apps.
				if _, err := r.eng.SendMessage(ctx, protocol.ContinueID(th.LastRunCutOff), protocol.MessageSendParams{ThreadID: r.th.ID, Text: protocol.ContinuePrompt, AfterRun: th.LastRunCutOff, StartedBy: protocol.RunByUser}); err != nil {
					t.Fatal(err)
				}
			}
			r.gets("fix it")
			r.shows("fix it")
		})
		run("message, then another", func(t *testing.T, r *cardRig) {
			r.endAsItStarts(killed, func() { r.send("fix it") })
			r.send("and test it")
			r.eng.StartEffectWorkers(ctx)
			r.gets("fix it", "and test it")
			r.shows("fix it", "and test it")
			r.send("thanks")
			r.gets("fix it", "and test it", "thanks")
		})
		run("message, then a report", func(t *testing.T, r *cardRig) {
			r.endAsItStarts(killed, func() { r.send("fix it") })
			r.notify("the crew is done")
			r.eng.StartEffectWorkers(ctx)
			r.gets("fix it", "the crew is done")
			r.shows("fix it")
		})
		run("notification", func(t *testing.T, r *cardRig) {
			r.endAsItStarts(killed, func() { r.notify("the crew is done") })
			r.eng.StartEffectWorkers(ctx)
			r.gets("the crew is done")
			r.shows()
		})
		run("notification, twice", func(t *testing.T, r *cardRig) {
			r.endAsItStarts(killed, func() { r.notify("the crew is done") })
			r.endAsItStarts(killed, func() { r.eng.StartEffectWorkers(ctx) })
			r.send("go on")
			r.eng.StartEffectWorkers(ctx)
			r.gets("the crew is done", "go on")
			r.shows("go on")
		})
		run("answer", func(t *testing.T, r *cardRig) {
			card := r.card(protocol.RequestKindClarify, false)
			r.endAsItStarts(killed, func() { r.answer(card.ID) })
			r.eng.StartEffectWorkers(ctx)
			r.gets(cardAnswer)
			r.waitState(card.ID, store.AnswerDelivered)
		})
		run("message with an answer", func(t *testing.T, r *cardRig) {
			card := r.card(protocol.RequestKindClarify, false)
			r.eng.closed.Store(true) // So that the answer waits for the next turn.
			r.answer(card.ID)
			r.eng.closed.Store(false)
			r.endAsItStarts(killed, func() { r.send("fix it") })
			r.eng.StartEffectWorkers(ctx)
			r.gets("fix it", cardAnswer)
			r.waitState(card.ID, store.AnswerDelivered)
		})
		run("message, and one more before it goes out", func(t *testing.T, r *cardRig) {
			r.endAsItStarts(killed, func() { r.send("fix it") }, func() { r.send("and test it") })
			r.eng.StartEffectWorkers(ctx)
			r.gets("fix it", "and test it")
			r.shows("fix it", "and test it")
		})
		run("stopped message", func(t *testing.T, r *cardRig) {
			r.endAsItStarts(killed, func() { r.send("fix it") }, func() {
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

// Crew news stays unread until an agent has it, so nobody may send it a second time.
func TestRestartWhileASessionStartsTellsCrewNewsOnce(t *testing.T) {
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
	w.start()
	r := &cardRig{t: t, st: w.st, eng: w.eng, mock: w.mock, th: w.captain}
	waitUntil(t, 10*time.Second, func() bool {
		_ = w.eng.TellCrewNews(t.Context(), w.captain.ID) // As the server does every few seconds.
		return w.unread() == 0
	}, "it stays unread")
	r.gets("out of memory")
}
