package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/sqlite"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/daemon/store"
	"glitched-nova/internal/protocol"
)

// newsWorld is a Captain with a crew thread whose runs the test makes up.
type newsWorld struct {
	t             *testing.T
	st            *store.Store
	eng           *Engine
	mock          *provider.MockAdapter
	captain, crew protocol.Thread
}

func newNewsWorld(t *testing.T, captainTurns ...provider.MockTurnScript) *newsWorld {
	w := &newsWorld{t: t, st: openTestStore(t)}
	w.start(captainTurns...)
	create := func(p protocol.ThreadCreateParams) protocol.Thread {
		p.ProviderID, p.ModelID = provider.MockDriverID, "mock-fast"
		th, err := w.st.CreateThread(t.Context(), p)
		if err != nil {
			t.Fatal(err)
		}
		return th
	}
	w.captain = create(protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, Title: "Captain"})
	w.crew = create(protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, Title: "Worker", CaptainID: w.captain.ID, ParentThreadID: w.captain.ID})
	return w
}

// start starts a daemon's engine on what the last one left.
func (w *newsWorld) start(captainTurns ...provider.MockTurnScript) {
	w.t.Helper()
	w.mock = provider.NewMockAdapter(captainTurns...)
	eng, err := NewEngine(Config{Store: w.st, Registry: provider.NewRegistry(w.mock), EffectPollInterval: 5 * time.Millisecond})
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := eng.RecoverOnBoot(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
	eng.EnableCaptainReactor().SetCoalesceWindow(5 * time.Millisecond)
	eng.StartEffectWorkers(context.Background())
	w.t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	w.eng = eng
}

func (w *newsWorld) begin(runID string) {
	w.t.Helper()
	if err := w.st.UpdateThreadRuntimeState(w.t.Context(), w.crew.ID, protocol.ThreadStatusWorking, runID, false); err != nil {
		w.t.Fatal(err)
	}
}

func (w *newsWorld) end(runID string, status protocol.RunStatus, errMsg string) {
	w.t.Helper()
	_ = w.st.UpdateThreadRuntimeState(w.t.Context(), w.crew.ID, protocol.ThreadStatusIdle, "", false)
	w.eng.CaptainReactor().handleThreadRunEnd(w.crew.ID, runID, status, errMsg)
}

func (w *newsWorld) report(state, text string) {
	w.t.Helper()
	if _, err := w.eng.DeliverAgentNotification(w.t.Context(), AgentNotificationParams{TargetThreadID: w.captain.ID, FromThreadID: w.crew.ID, FromTitle: "Worker", State: state, Summary: text}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *newsWorld) unread() int {
	rows, _ := w.st.UnreadCrewReports(context.Background(), w.captain.ID)
	return len(rows)
}

// turns is what the Captain's agent was given since the engine started.
func (w *newsWorld) turns() (out []string) {
	for _, s := range w.mock.Sessions() {
		for _, turn := range s.SentTurns() {
			out = append(out, turn.Text)
		}
	}
	return out
}

func (w *newsWorld) waitTurns(n int) []string {
	w.t.Helper()
	waitUntil(w.t, 5*time.Second, func() bool { return len(w.turns()) >= n }, fmt.Sprintf("the Captain never got turn %d", n))
	return w.turns()
}

// busy gives the Captain a turn that lasts until the returned function.
func (w *newsWorld) busy() (finish func()) {
	w.t.Helper()
	send(w.t, w.eng, w.captain.ID)
	waitUntil(w.t, 5*time.Second, func() bool {
		reqs, _ := w.st.ListRuntimeRequests(context.Background(), protocol.RequestListParams{ThreadID: w.captain.ID, Status: protocol.RequestStatusPending})
		return len(reqs) == 1
	}, "the Captain isn't busy")
	return func() {
		w.t.Helper()
		if _, err := w.eng.RespondRequest(context.Background(), "", protocol.RequestResolveParams{ID: "gate", Resolution: protocol.RuntimeRequestResolution{Decision: "allow"}}); err != nil {
			w.t.Fatal(err)
		}
	}
}

func (w *newsWorld) quiet(turns int) {
	w.t.Helper()
	time.Sleep(250 * time.Millisecond)
	if got := w.turns(); len(got) != turns {
		w.t.Errorf("the Captain got %d turns, want %d:\n%s", len(got), turns, strings.Join(got, "\n=====\n"))
	}
}

var gated = provider.MockTurnScript{Requests: []provider.MockRequestScript{{ID: "gate", Kind: protocol.RequestKindPermission, Title: "Hold"}}, TextChunks: []string{"Done."}, Outcome: "settled"}

func TestNewsForABusyThreadIsOneTurn(t *testing.T) {
	w := newNewsWorld(t, gated)
	finish := w.busy()
	for i := range 9 {
		w.report("working", fmt.Sprintf("Step %d.", i))
		w.end(fmt.Sprintf("run%d", i), protocol.RunStatusCompleted, "")
	}
	w.report("working", "Step 8.") // Again.
	w.end("run9", protocol.RunStatusCompleted, "")
	if _, err := w.eng.SendMessage(t.Context(), "", protocol.MessageSendParams{ThreadID: w.captain.ID, Text: "From the user", Delivery: "queue"}); err != nil {
		t.Fatal(err)
	}
	finish()
	turns := w.waitTurns(3)
	if turns[1] != "From the user" {
		t.Errorf("the user's message came as %q", turns[1])
	}
	for i := range 9 {
		if n := strings.Count(turns[2], fmt.Sprintf("Step %d.", i)); n != 1 {
			t.Errorf("step %d is there %d times", i, n)
		}
	}
	if strings.Index(turns[2], "Step 0.") > strings.Index(turns[2], "Step 8.") {
		t.Error("the oldest isn't first")
	}
	if strings.Count(turns[2], "Status: completed") != 1 || !strings.Contains(turns[2], "Run: run9") {
		t.Errorf("want the newest result only:\n%s", turns[2])
	}
	w.quiet(3)
	if n := w.unread(); n != 0 {
		t.Errorf("%d are unread", n)
	}
}

func TestReportAndEndOfItsRunAreOne(t *testing.T) {
	w := newNewsWorld(t)
	w.begin("run1")
	w.report("final", "All green.")
	w.end("run1", protocol.RunStatusCompleted, "")
	if turns := w.waitTurns(1); !strings.Contains(turns[0], "All green.") || !strings.Contains(turns[0], "State: final") {
		t.Errorf("the Captain got %q", turns[0])
	}
	w.quiet(1)

	// A failure after the report is news, and so is the next run.
	w.begin("run2")
	w.report("final", "Green again.")
	w.waitTurns(2)
	waitUntil(t, 5*time.Second, func() bool { // Else it is steered into the turn.
		th, err := w.st.GetThread(t.Context(), w.captain.ID)
		return err == nil && w.unread() == 0 && !w.eng.threadBusy(th)
	}, "the Captain stays busy")
	w.end("run2", protocol.RunStatusFailed, "out of memory")
	if turns := w.waitTurns(3); !strings.Contains(turns[2], "out of memory") {
		t.Errorf("the Captain got %q", turns[2])
	}
	w.end("run3", protocol.RunStatusCompleted, "")
	w.waitTurns(4)
}

// An older novad on the crew's machine sends both, without a link between them.
func TestNewsFromAnOlderMachine(t *testing.T) {
	w := newNewsWorld(t)
	var rows []store.CrewReport
	for i, payload := range []string{
		`{"message":{"fromTitle":"Worker","state":"final","summary":"All green."},"captainId":"` + w.captain.ID + `"}`,
		`{"run":{"runId":"run1","title":"Worker","status":"completed","summary":"I am done."},"captainId":"` + w.captain.ID + `"}`,
		`{"message":{"state":"final","summary":"cut"},"wakePrompt":"The whole text.","captainId":"` + w.captain.ID + `"}`,
	} {
		rows = append(rows, store.CrewReport{ID: fmt.Sprintf("vm/%d", i), ThreadID: w.crew.ID, TargetID: w.captain.ID, Payload: json.RawMessage(payload), CreatedAt: time.Now().Add(time.Duration(i))})
	}
	if err := w.st.ReceiveCrewReports(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	for range 3 { // The hub looks each second.
		if err := w.eng.TellCrewNews(t.Context(), w.captain.ID); err != nil {
			t.Fatal(err)
		}
	}
	turn := w.waitTurns(1)[0]
	for _, want := range []string{"All green.", "I am done.", "The whole text."} {
		if !strings.Contains(turn, want) {
			t.Errorf("%q is missing in\n%s", want, turn)
		}
	}
	w.quiet(1)
	if items, _ := w.st.ListTurnItems(t.Context(), w.captain.ID, ""); len(items) != 3 {
		t.Errorf("%d cards, want 3", len(items))
	}
}

func TestReadNewsStartsNoTurn(t *testing.T) {
	w := newNewsWorld(t, gated)
	finish := w.busy()
	w.report("final", "All green.")
	w.end("run1", protocol.RunStatusCompleted, "")
	other, err := w.eng.CrewNews(t.Context(), w.crew.ID, protocol.CrewNewsParams{ThreadIDs: []string{w.crew.ID}})
	if err != nil || len(other) != 0 {
		t.Errorf("another thread reads %v, %v", other, err)
	}
	news, err := w.eng.CrewNews(t.Context(), w.captain.ID, protocol.CrewNewsParams{ThreadIDs: []string{w.crew.ID}})
	if err != nil || len(news) != 2 {
		t.Fatalf("news = %+v, %v", news, err)
	}
	// Another thread can't mark it, and what isn't marked stays unread.
	if _, err := w.eng.CrewNews(t.Context(), w.crew.ID, protocol.CrewNewsParams{Read: []string{news[0].ID, news[1].ID}}); err != nil || w.unread() != 2 {
		t.Fatalf("%d unread, %v", w.unread(), err)
	}
	w.end("run2", protocol.RunStatusCompleted, "") // Not in what it has read, but takes the place of run1.
	left, err := w.eng.CrewNews(t.Context(), w.captain.ID, protocol.CrewNewsParams{ThreadIDs: []string{w.crew.ID}, Read: []string{news[0].ID, news[1].ID}})
	if err != nil || len(left) != 1 || w.unread() != 1 {
		t.Fatalf("left = %+v, %v", left, err)
	}
	if left, err = w.eng.CrewNews(t.Context(), w.captain.ID, protocol.CrewNewsParams{ThreadIDs: []string{w.crew.ID}, Read: []string{left[0].ID}}); err != nil || len(left) != 0 {
		t.Fatalf("left = %+v, %v", left, err)
	}
	finish()
	w.quiet(1)
}

// The provider never says that it has the turn: the daemon stops before.
func TestFailureOutlivesTheDaemon(t *testing.T) {
	w := newNewsWorld(t, provider.MockTurnScript{WaitUntilStopped: true})
	w.end("run1", protocol.RunStatusFailed, "out of memory")
	w.waitTurns(1)
	if news, _ := w.eng.CrewNews(t.Context(), w.captain.ID, protocol.CrewNewsParams{ThreadIDs: []string{w.crew.ID}}); len(news) != 1 || news[0].ID != "" {
		t.Errorf("the Captain can read %+v beside the turn that has it", news)
	}
	if err := w.eng.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if w.unread() != 1 {
		t.Fatal("it counts as read")
	}
	(&cardRig{t: t, st: w.st, th: w.captain}).restsAfterRestart() // Only the news starts it.
	w.start()
	if err := w.eng.TellCrewNews(t.Context(), w.captain.ID); err != nil {
		t.Fatal(err)
	}
	if turn := w.waitTurns(1)[0]; !strings.Contains(turn, "out of memory") {
		t.Errorf("the Captain got %q", turn)
	}
	waitUntil(t, 5*time.Second, func() bool { return w.unread() == 0 }, "it stays unread")
	if items, _ := w.st.ListTurnItems(t.Context(), w.captain.ID, ""); len(items) != 1 {
		t.Errorf("%d cards, want 1", len(items))
	}
}

// The Captain's turn, which had the news, goes on by itself. It gets the news again.
func TestFailureReachesTheTurnThatGoesOn(t *testing.T) {
	w := newNewsWorld(t, provider.MockTurnScript{WaitUntilStopped: true})
	w.end("run1", protocol.RunStatusFailed, "out of memory")
	w.waitTurns(1)
	if err := w.eng.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	work := provider.MockTurnScript{StepDelay: 5 * time.Millisecond}
	for range 80 {
		work.TextChunks = append(work.TextChunks, "x")
	}
	w.start(work)
	if turn := w.waitTurns(1)[0]; !strings.Contains(turn, protocol.ContinuePrompt) {
		t.Errorf("the Captain got %q", turn)
	}
	waitUntil(t, 5*time.Second, func() bool {
		_ = w.eng.TellCrewNews(t.Context(), w.captain.ID) // As the server does every few seconds.
		return w.unread() == 0
	}, "it stays unread")
	told := w.turns()
	for _, s := range w.mock.Sessions() {
		for _, steer := range s.RecordedSteers() {
			told = append(told, steer.Text)
		}
	}
	if n := strings.Count(strings.Join(told, "\n"), "out of memory"); n != 1 {
		t.Errorf("the Captain was told %d times: %q", n, told)
	}
}

func TestRefusedNewsTurnIsNotRepeated(t *testing.T) {
	refused := provider.MockTurnScript{Outcome: "error", Error: "not logged in"}
	w := newNewsWorld(t, refused, refused)
	w.end("run1", protocol.RunStatusFailed, "out of memory")
	w.waitTurns(1)
	for range 3 {
		_ = w.eng.TellCrewNews(t.Context(), w.captain.ID)
	}
	w.quiet(1)
	w.report("working", "Trying again.") // The next signal takes all of it.
	turn := w.waitTurns(2)[1]
	if !strings.Contains(turn, "out of memory") || !strings.Contains(turn, "Trying again.") {
		t.Errorf("the Captain got %q", turn)
	}
	w.quiet(2)
	if w.unread() != 2 {
		t.Errorf("%d unread, want 2", w.unread())
	}
}

func TestUrgentNewsReachesTheRunningTurn(t *testing.T) {
	noAck := false
	for name, c := range map[string]struct {
		script provider.MockTurnScript
		after  int // turns with it after the steer
	}{
		"taken":   {script: provider.MockTurnScript{StepDelay: 5 * time.Millisecond}},
		"dropped": {script: provider.MockTurnScript{StepDelay: 5 * time.Millisecond, DropSteers: true}, after: 1},
		"unsaid":  {script: provider.MockTurnScript{StepDelay: 5 * time.Millisecond, AckSteers: &noAck}, after: 1},
	} {
		t.Run(name, func(t *testing.T) {
			script := c.script
			for range 80 {
				script.TextChunks = append(script.TextChunks, "x")
			}
			w := newNewsWorld(t, script)
			send(t, w.eng, w.captain.ID)
			waitUntil(t, 5*time.Second, func() bool { return w.eng.canSteer(w.captain.ID, nil) && len(w.turns()) == 1 }, "the Captain isn't busy")
			w.report("working", "Halfway.")
			w.report("needs_you", "Which colour?")
			waitUntil(t, 5*time.Second, func() bool { return len(w.mock.Sessions()[0].RecordedSteers()) == 1 }, "it wasn't steered")
			if text := w.mock.Sessions()[0].RecordedSteers()[0].Text; !strings.Contains(text, "Which colour?") || strings.Contains(text, "Halfway.") {
				t.Errorf("steered %q", text)
			}
			if name == "unsaid" { // Its session ends without a word about the steer.
				_ = w.mock.Sessions()[0].Close()
			}
			turn := w.waitTurns(2)[1]
			if !strings.Contains(turn, "Halfway.") || strings.Count(turn, "Which colour?") != c.after {
				t.Errorf("the turn after has %q", turn)
			}
			waitUntil(t, 5*time.Second, func() bool { return w.unread() == 0 }, "some stays unread")
			w.quiet(2)
		})
	}
}

// A question for a thread in crew_wait is for the tool's output. The provider
// could take a steer before the tool has seen it.
func TestQuestionWaitsForCrewWait(t *testing.T) {
	script := provider.MockTurnScript{StepDelay: 25 * time.Millisecond}
	for range 200 {
		script.TextChunks = append(script.TextChunks, "x")
	}
	w := newNewsWorld(t, script)
	send(t, w.eng, w.captain.ID)
	waitUntil(t, 5*time.Second, func() bool { return w.eng.canSteer(w.captain.ID, nil) && len(w.turns()) == 1 }, "the Captain isn't busy")
	steers := func() int { return len(w.mock.Sessions()[0].RecordedSteers()) }
	ask := func() []protocol.CrewNews {
		news, err := w.eng.CrewNews(t.Context(), w.captain.ID, protocol.CrewNewsParams{ThreadIDs: []string{w.crew.ID}, Until: time.Now().Add(time.Minute)})
		if err != nil {
			t.Fatal(err)
		}
		return news
	}
	ask()
	w.report("needs_you", "Which colour?")
	w.report("needs_you", "Which colour?")
	if news := ask(); len(news) != 2 || news[0].ID == "" || steers() != 0 {
		t.Errorf("crew_wait gets %+v, %d steers", news, steers())
	}
	if _, err := w.eng.CrewNews(t.Context(), w.captain.ID, protocol.CrewNewsParams{}); err != nil { // The call is over.
		t.Fatal(err)
	}
	if err := w.eng.TellCrewNews(t.Context(), w.captain.ID); err != nil { // The hub does it each second.
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool { return steers() == 1 }, "what crew_wait didn't take isn't steered")
}

func TestNewsBeyondTheLimitComesInTheNextTurn(t *testing.T) {
	w := newNewsWorld(t, gated)
	finish := w.busy()
	for i := range 12 {
		w.report("working", fmt.Sprintf("Part %d. %s", i, strings.Repeat("x", 3900)))
	}
	finish()
	turns := w.waitTurns(3)
	if len(turns[1]) > maxNewsBytes+1000 || !strings.Contains(turns[1], "Part 0.") || !strings.Contains(turns[2], "Part 11.") {
		t.Errorf("turns of %d and %d bytes", len(turns[1]), len(turns[2]))
	}
	w.quiet(3)
}

// The hub takes a machine's reports only from the crew that it has there.
func TestNewsPassedUpToAnotherMachineIsFromOneOfItsOwn(t *testing.T) {
	w := newNewsWorld(t)
	starter, err := w.st.CreateCrewThread(t.Context(), "thr_starter", protocol.ThreadCreateParams{Title: "Starter"}, store.CrewCaptain{CaptainID: "thr_away", ParentThreadID: "thr_away"})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.st.ReceiveCrewReports(t.Context(), []store.CrewReport{{ID: "vm/1", ThreadID: "thr_third", TargetID: starter.ID, CreatedAt: time.Now(),
		Payload: json.RawMessage(`{"run":{"runId":"r","title":"Painter","status":"failed","error":"out of memory","crewThreadId":"thr_third"},"captainId":"thr_away"}`)}}); err != nil {
		t.Fatal(err)
	}
	w.eng.passUpNewsOfEnded(starter.ID)
	left, err := w.st.UnsentCrewReports(t.Context())
	if err != nil || len(left) != 1 || left[0].ThreadID != starter.ID || left[0].TargetID != "thr_away" {
		t.Fatalf("passed up %+v, %v", left, err)
	}
	for _, want := range []string{"thr_third", "out of memory", `"state":"failed"`} {
		if !strings.Contains(string(left[0].Payload), want) {
			t.Errorf("%s is missing in %s", want, left[0].Payload)
		}
	}
}

// The daemon stops after it stored a run's end, and before it stored its news.
func TestRunEndOutlivesTheDaemon(t *testing.T) {
	for name, kind := range map[string]protocol.ThreadCreateParams{"crew": {Kind: protocol.ThreadKindSubagent}, "thread below a Captain": {}} {
		t.Run(name, func(t *testing.T) { testRunEndOutlivesTheDaemon(t, kind) })
	}
}

func testRunEndOutlivesTheDaemon(t *testing.T, p protocol.ThreadCreateParams) {
	w := newNewsWorld(t)
	if p.Kind == "" {
		p.Title, p.ParentThreadID, p.ProviderID, p.ModelID = "Worker", w.captain.ID, provider.MockDriverID, "mock-fast"
		th, err := w.st.CreateThread(t.Context(), p)
		if err != nil {
			t.Fatal(err)
		}
		w.crew = th
	}
	w.eng.CaptainReactor().Stop() // So nothing comes after the end.
	send(t, w.eng, w.crew.ID)
	waitUntil(t, 5*time.Second, func() bool {
		runs, err := w.st.ListRuns(t.Context(), w.crew.ID)
		return err == nil && len(runs) == 1 && runs[0].Status == protocol.RunStatusCompleted
	}, "the run never ended")
	for _, turns := range []int{1, 0} { // Once.
		if err := w.eng.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		if w.unread() != 0 {
			t.Fatal("the news is there without a restart")
		}
		w.start()
		if turns == 1 && !strings.Contains(w.waitTurns(1)[0], "Worker") {
			t.Errorf("the Captain got %q", w.turns())
		}
		w.quiet(turns)
	}
}

// News counts as told only once the turn or steer with it is stored (CAP-193).
func TestNewsIsToldAgainIfItsTurnWasNotStored(t *testing.T) {
	long := provider.MockTurnScript{StepDelay: 5 * time.Millisecond}
	for range 200 {
		long.TextChunks = append(long.TextChunks, "x")
	}
	short := long
	short.TextChunks = short.TextChunks[:60]
	sql := func(w *newsWorld, sql string) {
		w.t.Helper()
		if _, err := w.st.WriteTx(context.Background(), []sqlite.Statement{{SQL: sql}}); err != nil {
			w.t.Fatal(err)
		}
	}
	fail := func(w *newsWorld) {
		sql(w, `CREATE TRIGGER disk_full BEFORE INSERT ON effect_outbox BEGIN SELECT RAISE(ABORT, 'disk full'); END`)
	}
	drop := func(w *newsWorld) { sql(w, `DROP TRIGGER IF EXISTS disk_full`) }
	// An older report was told before, and its provider refused it.
	refused := func(w *newsWorld) {
		if err := w.st.ReceiveCrewReports(w.t.Context(), []store.CrewReport{{ID: "old", ThreadID: w.crew.ID, TargetID: w.captain.ID, CreatedAt: time.Now(),
			Payload: json.RawMessage(`{"message":{"state":"working","summary":"Look now.","delivery":"interrupt"},"shown":true}`)}}); err != nil {
			w.t.Fatal(err)
		}
		w.eng.toldNews.Store("old", w.captain.ID)
	}
	for name, c := range map[string]struct {
		script provider.MockTurnScript
		tell   func(*newsWorld)
		got    func(*newsWorld) string
	}{
		"a new turn": {tell: func(w *newsWorld) {
			fail(w)
			w.report("needs_you", "Which colour?")
		}, got: func(w *newsWorld) string { return strings.Join(w.turns(), "\n") }},
		"a new turn, but the user is faster": {script: short, tell: func(w *newsWorld) {
			refused(w)
			fail(w)
			w.report("working", "Which colour?")
			drop(w)
			send(w.t, w.eng, w.captain.ID)
			w.waitTurns(1)
		}, got: func(w *newsWorld) string { return strings.Join(w.turns(), "\n") }},
		"the turn after a turn": {script: short, tell: func(w *newsWorld) {
			send(w.t, w.eng, w.captain.ID)
			w.waitTurns(1)
			w.report("working", "Which colour?")
			fail(w)
			waitUntil(w.t, 5*time.Second, func() bool {
				th, err := w.st.GetThread(context.Background(), w.captain.ID)
				return err == nil && !w.eng.threadBusy(th) && !w.eng.turnEnding(w.captain.ID)
			}, "the turn doesn't end")
		}, got: func(w *newsWorld) string { return strings.Join(w.turns(), "\n") }},
		"a steer": {script: long, tell: func(w *newsWorld) {
			send(w.t, w.eng, w.captain.ID)
			waitUntil(w.t, 5*time.Second, func() bool { return w.eng.canSteer(w.captain.ID, nil) && len(w.turns()) == 1 }, "the Captain isn't busy")
			refused(w)
			fail(w)
			_, _ = w.eng.DeliverAgentNotification(context.Background(), AgentNotificationParams{TargetThreadID: w.captain.ID, FromThreadID: w.crew.ID, State: "needs_you", Summary: "Which colour?"})
		}, got: func(w *newsWorld) string {
			var out []string
			for _, s := range w.mock.Sessions()[0].RecordedSteers() {
				out = append(out, s.Text)
			}
			return strings.Join(out, "\n")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newNewsWorld(t, c.script)
			c.tell(w)
			if text := c.got(w); strings.Contains(text, "Which colour?") || w.unread() == 0 {
				t.Fatalf("it was stored after all: %q, %d unread", text, w.unread())
			}
			drop(w)
			for range 3 { // The hub does it each second.
				if err := w.eng.TellCrewNews(t.Context(), w.captain.ID); err != nil {
					t.Fatal(err)
				}
			}
			waitUntil(t, 5*time.Second, func() bool { return strings.Contains(c.got(w), "Which colour?") && w.unread() == 0 }, "the Captain never got it")
			if text := c.got(w); strings.Count(text, "Which colour?") != 1 {
				t.Errorf("the Captain got %q", text)
			}
			if runs, err := w.st.ListRuns(t.Context(), w.captain.ID); err != nil || slices.ContainsFunc(runs, func(r protocol.Run) bool { return r.Status == protocol.RunStatusInterrupted }) {
				t.Errorf("a turn was interrupted: %+v, %v", runs, err)
			}
		})
	}
}

// The daemon stops while a starter has news that it hasn't read, with a card in
// its chat. Only a starter that the user had stopped leaves it to the Captain.
func TestShownNewsWakesNoStoppedStarter(t *testing.T) {
	for name, stopped := range map[string]bool{"stopped by the user": true, "ended by the restart": false} {
		t.Run(name, func(t *testing.T) {
			w := newNewsWorld(t, gated)
			captain, starter := w.captain, w.crew
			mate, err := w.st.CreateThread(t.Context(), protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, Title: "Mate", CaptainID: captain.ID, ParentThreadID: starter.ID,
				ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
			if err != nil {
				t.Fatal(err)
			}
			w.captain, w.crew = starter, mate
			w.busy()
			w.end("run1", protocol.RunStatusCompleted, "")
			w.report("working", "Halfway.")
			waitUntil(t, 5*time.Second, func() bool {
				rows, _ := w.st.UnreadCrewReports(context.Background(), starter.ID)
				return len(rows) == 2 && !slices.ContainsFunc(rows, func(r store.CrewReport) bool { return !strings.Contains(string(r.Payload), `"shown":true`) })
			}, "the starter has no cards")
			if err := w.eng.Shutdown(context.Background()); err != nil {
				t.Fatal(err)
			}
			if stopped { // The daemon ends before the news is passed up.
				runs, err := w.st.ListRuns(t.Context(), starter.ID)
				if err != nil || len(runs) != 1 {
					t.Fatalf("runs = %+v, %v", runs, err)
				}
				now := time.Now()
				if err := w.st.UpdateRunStatus(t.Context(), runs[0].ID, protocol.RunStatusInterrupted, "", "", nil, &now); err != nil {
					t.Fatal(err)
				}
			} else { // That run went on by itself before, so only the news starts it.
				(&cardRig{t: t, st: w.st, th: starter}).restsAfterRestart()
			}
			w.start()
			for range 3 {
				for _, id := range []string{starter.ID, captain.ID} { // The hub does it each second.
					if err := w.eng.TellCrewNews(t.Context(), id); err != nil {
						t.Fatal(err)
					}
				}
			}
			if turn := w.waitTurns(1)[0]; !strings.Contains(turn, "run1") || !strings.Contains(turn, "Halfway.") {
				t.Errorf("the turn has %q", turn)
			}
			want := 2 // With the run that the restart ended.
			if stopped {
				want = 1
				w.quiet(1)
			}
			if runs, err := w.st.ListRuns(t.Context(), starter.ID); err != nil || len(runs) != want {
				t.Errorf("the starter has %d runs, want %d, %v", len(runs), want, err)
			}
		})
	}
}

// The Captain is told of news passed up to it once it has it all, so that it is
// one turn.
func TestNewsPassedUpIsToldAtOnce(t *testing.T) {
	w := newNewsWorld(t)
	var rows []store.CrewReport
	for i := range 10 {
		rows = append(rows, store.CrewReport{ID: fmt.Sprint(i), ThreadID: w.crew.ID, TargetID: w.crew.ID, CreatedAt: time.Now(),
			Payload: json.RawMessage(fmt.Sprintf(`{"message":{"state":"working","summary":"Step %d."},"captainId":%q}`, i, w.captain.ID))})
	}
	if err := w.st.ReceiveCrewReports(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	// Each takes a while, and a card that comes before the last one is noted.
	if _, err := w.st.WriteTx(t.Context(), []sqlite.Statement{{SQL: `CREATE TABLE early (id TEXT)`},
		{SQL: `CREATE TRIGGER slow AFTER UPDATE OF target_id ON crew_inbox BEGIN
			SELECT (WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM c WHERE i < 100000) SELECT count(*) FROM c); END`},
		{SQL: `CREATE TRIGGER early_card AFTER INSERT ON turn_items WHEN EXISTS (SELECT 1 FROM crew_inbox WHERE target_id = '` + w.crew.ID + `')
			BEGIN INSERT INTO early VALUES (NEW.id); END`}}); err != nil {
		t.Fatal(err)
	}
	w.eng.passUpNews(t.Context(), w.crew.ID, nil)
	if turn := w.waitTurns(1)[0]; strings.Count(turn, "Step ") != len(rows) {
		t.Errorf("the turn has %d of %d", strings.Count(turn, "Step "), len(rows))
	}
	if early, err := w.st.ReadQuery(t.Context(), `SELECT id FROM early`); err != nil || len(early.Values) != 0 {
		t.Errorf("%d cards came before the last of the news, %v", len(early.Values), err)
	}
	w.quiet(1)
}

// A turn for news takes along what came before its agent was ready.
func TestNewsInterruptsNoTurnThatHasIt(t *testing.T) {
	w := newNewsWorld(t, gated)
	finish := w.busy()
	if err := w.st.ReceiveCrewReports(t.Context(), []store.CrewReport{{ID: "new", ThreadID: w.crew.ID, TargetID: w.captain.ID, CreatedAt: time.Now(),
		Payload: json.RawMessage(`{"message":{"state":"working","summary":"Look now.","delivery":"interrupt"}}`)}}); err != nil {
		t.Fatal(err)
	}
	th, err := w.st.GetThread(t.Context(), w.captain.ID)
	if err != nil {
		t.Fatal(err)
	}
	w.eng.newsRuns.Store(th.ActiveRunID, []string{"new"})
	if err := w.eng.TellCrewNews(t.Context(), w.captain.ID); err != nil {
		t.Fatal(err)
	}
	finish()
	waitUntil(t, 5*time.Second, func() bool { return w.unread() == 0 }, "it stays unread")
	w.quiet(1)
	if runs, err := w.st.ListRuns(t.Context(), w.captain.ID); err != nil || len(runs) != 1 || runs[0].Status != protocol.RunStatusCompleted {
		t.Errorf("runs = %+v, %v", runs, err)
	}
}

// The starter's chat has the card already, but the starter is archived before
// its agent gets the news (CAP-183).
func TestNewsOfAnArchivedStarterGoesToTheCaptain(t *testing.T) {
	w := newNewsWorld(t, gated)
	captain, starter := w.captain, w.crew
	mate, err := w.st.CreateThread(t.Context(), protocol.ThreadCreateParams{Kind: protocol.ThreadKindSubagent, Title: "Mate", CaptainID: captain.ID, ParentThreadID: starter.ID,
		ProviderID: provider.MockDriverID, ModelID: "mock-fast"})
	if err != nil {
		t.Fatal(err)
	}
	w.captain, w.crew = starter, mate
	w.busy() // For good: nobody answers.
	w.end("run1", protocol.RunStatusCompleted, "")
	w.end("run2", protocol.RunStatusCompleted, "")
	cards := func(threadID string) string {
		items, _ := w.st.ListTurnItems(t.Context(), threadID, "")
		raw, _ := json.Marshal(items)
		return string(raw)
	}
	waitUntil(t, 5*time.Second, func() bool {
		return strings.Contains(cards(starter.ID), "run1") && strings.Contains(cards(starter.ID), "run2")
	}, "the starter has no cards")
	tick := func() { // The hub does it each second.
		t.Helper()
		if err := w.eng.TellCrewNews(t.Context(), starter.ID); err != nil {
			t.Fatal(err)
		}
	}
	tick()
	if w.unread() != 2 {
		t.Fatalf("the starter has %d unread before it is archived, want 2", w.unread())
	}

	rows, err := w.st.UnreadCrewReports(t.Context(), starter.ID)
	if err != nil {
		t.Fatal(err)
	}
	w.eng.steeredNews.Store("steer", []string{rows[0].ID}) // Its agent is getting this one.
	if _, err := w.st.SetThreadArchived(t.Context(), starter.ID, true); err != nil {
		t.Fatal(err)
	}
	tick()
	waitUntil(t, 5*time.Second, func() bool { return strings.Contains(cards(captain.ID), "run2") }, "the Captain was never told")
	if strings.Contains(cards(captain.ID), "run1") || w.unread() != 1 {
		t.Errorf("the Captain got what the starter's agent is getting: %s", cards(captain.ID))
	}
	w.eng.newsRuns.Store("never sent", []string{rows[0].ID})
	w.eng.newsRuns.Store("stopped", []string{rows[0].ID})
	for _, end := range []func(){
		func() { w.eng.steeredNews.Delete("steer") }, // It didn't take it.
		func() { w.eng.endUnsentRun(t.Context(), starter, "never sent", "") },
		func() { w.eng.notifyThreadRunEnd(starter.ID, "stopped", protocol.RunStatusInterrupted, "") },
	} {
		if tick(); w.unread() != 1 {
			t.Error("the Captain got news that the starter's agent may be getting")
		}
		end()
	}
	tick()
	waitUntil(t, 5*time.Second, func() bool { return strings.Contains(cards(captain.ID), "run1") }, "the Captain never got what the starter's agent didn't take")
	if w.unread() != 0 {
		t.Errorf("the starter still has %d unread", w.unread())
	}
}

// News that is still being told as the daemon stops may start the reactor once
// more. The daemon waits for that news, but not forever.
func TestReactorStopsThoughNewsStartsIt(t *testing.T) {
	w := newNewsWorld(t)
	r := w.eng.CaptainReactor()
	unlock := sync.OnceFunc(w.eng.threadLocks.Lock(w.captain.ID)) // Holds up the telling.
	defer unlock()
	w.end("run1", protocol.RunStatusCompleted, "")
	is := func(cond func() bool) func() bool {
		return func() bool { r.mu.Lock(); defer r.mu.Unlock(); return cond() }
	}
	waitUntil(t, 5*time.Second, is(func() bool { return r.inflight == 1 }), "the news is not being told")
	stopped := make(chan struct{})
	go func() { r.Stop(); close(stopped) }()
	waitUntil(t, 5*time.Second, is(func() bool { return r.stopped }), "the reactor doesn't stop")
	w.eng.EnableCaptainReactor()
	unlock()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Error("the reactor never stopped")
		r.cond.Broadcast() // For the shutdown of the test.
	}
}

// The daemon can end at any point while it shows a report, so the card and the
// note that there is one are stored together.
func TestReportHasOneCardAfterAStopInBetween(t *testing.T) {
	w := newNewsWorld(t)
	var rows []store.CrewReport
	for i, payload := range []string{
		`{"message":{"fromTitle":"Worker","state":"final","summary":"All green."},"captainId":"` + w.captain.ID + `"}`,
		`{"run":{"runId":"run1","title":"Worker","status":"completed","summary":"I am done."},"captainId":"` + w.captain.ID + `"}`,
	} {
		rows = append(rows, store.CrewReport{ID: fmt.Sprintf("vm/%d", i), ThreadID: w.crew.ID, TargetID: w.captain.ID, Payload: json.RawMessage(payload), CreatedAt: time.Now().Add(time.Duration(i))})
	}
	if err := w.st.ReceiveCrewReports(t.Context(), rows); err != nil {
		t.Fatal(err)
	}
	run := func(sql string) {
		t.Helper()
		if _, err := w.st.WriteTx(t.Context(), []sqlite.Statement{{SQL: sql}}); err != nil {
			t.Fatal(err)
		}
	}
	cards := func() int {
		items, err := w.st.ListTurnItems(t.Context(), w.captain.ID, "")
		if err != nil {
			t.Fatal(err)
		}
		return len(items)
	}
	run(`CREATE TRIGGER stop BEFORE UPDATE OF payload_json ON crew_inbox BEGIN SELECT RAISE(ABORT, 'stopped'); END`)
	if err := w.eng.TellCrewNews(t.Context(), w.captain.ID); err == nil || cards() != 0 {
		t.Fatalf("%d cards without a note of them: %v", cards(), err)
	}
	run(`DROP TRIGGER stop`)
	for range 2 {
		if err := w.eng.TellCrewNews(t.Context(), w.captain.ID); err != nil {
			t.Fatal(err)
		}
	}
	w.waitTurns(1)
	if n := cards(); n != 2 {
		t.Errorf("%d cards, want 2", n)
	}
}
