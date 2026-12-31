package orchestrator

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
	"glitched-nova/internal/testscript"
)

// runFakeClaudeBackground mimics CLI 2.1.358 with background work. A message
// "start suite", "start helper" or "start server" starts that work and ends the
// turn; with "and stay" the turn goes on until the next message, which it leaves
// unanswered. The test then gives cues as files in dir, named 0, 1 and so on:
// "finish X" ends the work and has the CLI begin a turn of its own, "begin X"
// does so too, but that turn ends only once the next message is there, "drop X"
// ends the work without a turn, and "exit" ends the process.
func runFakeClaudeBackground(dir string) {
	var mu sync.Mutex // Held while a cue or a message is answered.
	out := json.NewEncoder(os.Stdout)
	write := func(frames ...map[string]any) {
		for _, f := range frames {
			_ = out.Encode(f)
		}
	}
	type frame = map[string]any
	system := func(subtype string, f frame) frame {
		f["type"], f["subtype"], f["session_id"] = "system", subtype, "fake_sess"
		return f
	}
	version := "2.1.358"
	if _, err := os.Stat(filepath.Join(dir, "legacy")); err == nil {
		version = "2.1.40"
	}
	initFrame := func() frame {
		return system("init", frame{"model": "claude-sonnet-4-6", "cwd": ".", "claude_code_version": version})
	}
	text := func(s string) frame {
		return frame{"type": "stream_event", "event": frame{"type": "content_block_delta", "index": 0, "delta": frame{"type": "text_delta", "text": s}}}
	}
	result := frame{"type": "result", "subtype": "success", "session_id": "fake_sess", "is_error": false}
	lifecycle := func(id, state string) frame {
		return frame{"type": "command_lifecycle", "command_uuid": id, "state": state}
	}
	tools := map[string]frame{
		"suite":  {"name": "Bash", "input": frame{"command": "go test ./...", "description": "full suite", "run_in_background": true}},
		"server": {"name": "Bash", "input": frame{"command": "cd web && npm run dev", "description": "dev server", "run_in_background": true}},
		"helper": {"name": "Agent", "input": frame{"description": "code search", "run_in_background": true}},
	}
	var running []string
	inTurn, ignoresNext := false, false
	list := func() frame {
		tasks := []frame{}
		for _, id := range running {
			tasks = append(tasks, frame{"task_id": id, "description": tools[id]["input"].(frame)["description"]})
		}
		return system("background_tasks_changed", frame{"tasks": tasks})
	}
	end := func(id, status string) []frame {
		var left []string
		for _, r := range running {
			if r != id {
				left = append(left, r)
			}
		}
		running = left
		return []frame{
			system("task_updated", frame{"task_id": id, "patch": frame{"status": status}}),
			system("task_notification", frame{"task_id": id, "status": status}), list(),
		}
	}
	write(initFrame())
	go func() {
		for n := 0; ; {
			raw, err := os.ReadFile(filepath.Join(dir, strconv.Itoa(n)))
			if err != nil {
				time.Sleep(5 * time.Millisecond)
				continue
			}
			n++
			what, id, _ := strings.Cut(string(raw), " ")
			mu.Lock()
			switch what {
			case "begin":
				write(append(end(id, "completed"), initFrame(), text("The "+id+" is done."))...)
				inTurn = true
			case "finish":
				write(append(end(id, "completed"), initFrame(), text("The "+id+" is done."), result)...)
			case "drop":
				write(end(id, "stopped")...)
			case "exit":
				os.Exit(0)
			}
			mu.Unlock()
		}
	}()
	in := bufio.NewScanner(os.Stdin)
	in.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for in.Scan() {
		var msg struct {
			Type      string          `json:"type"`
			UUID      string          `json:"uuid"`
			RequestID string          `json:"request_id"`
			Message   json.RawMessage `json:"message"`
			Request   struct {
				Subtype string `json:"subtype"`
				TaskID  string `json:"task_id"`
			} `json:"request"`
		}
		if json.Unmarshal(in.Bytes(), &msg) != nil {
			continue
		}
		mu.Lock()
		switch msg.Type {
		case "control_request":
			if msg.Request.Subtype == "stop_task" {
				// Acknowledge the request now. Only the later "drop" cue ends the task.
				id := msg.Request.TaskID
				if id == "helper" {
					write(frame{"type": "control_response", "response": frame{"subtype": "error", "request_id": msg.RequestID, "error": "helper refused"}})
					break
				}
				f, err := os.OpenFile(filepath.Join(dir, "stops"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
				if err != nil {
					panic(err)
				}
				_, _ = f.WriteString(id + "\n")
				_ = f.Close()
			}
			if msg.Request.Subtype == "interrupt" { // It ends helpers, not commands.
				_ = os.WriteFile(filepath.Join(dir, "interrupted"), nil, 0600)
				write(end("helper", "killed")...)
			}
			write(frame{"type": "control_response", "response": frame{"subtype": "success", "request_id": msg.RequestID, "response": frame{}}})
		case "user":
			write(lifecycle(msg.UUID, "queued"))
			if inTurn {
				inTurn = false
				write(result)
			}
			if ignoresNext {
				ignoresNext = false
				break
			}
			write(lifecycle(msg.UUID, "started"), initFrame())
			reply := "Answered."
			for id, tool := range tools {
				if !strings.Contains(string(msg.Message), "start "+id) {
					continue
				}
				use := frame{"type": "tool_use", "id": "use_" + id, "name": tool["name"], "input": tool["input"]}
				running = append(running, id)
				write(frame{"type": "assistant", "session_id": "fake_sess", "message": frame{"id": "msg_" + id, "content": []frame{use}}}, list(),
					system("task_started", frame{"task_id": id, "tool_use_id": "use_" + id, "description": tool["input"].(frame)["description"], "is_backgrounded": true}),
					frame{"type": "user", "session_id": "fake_sess", "message": frame{"content": []frame{{"type": "tool_result", "tool_use_id": "use_" + id, "content": "started"}}}})
				reply = "Waiting for the " + id + "."
			}
			if write(text(reply)); strings.Contains(string(msg.Message), "and stay") {
				inTurn, ignoresNext = true, true
				break
			}
			write(result, lifecycle(msg.UUID, "completed"))
		}
		mu.Unlock()
	}
}

// backgroundCrew is a crew thread on the fake Claude above, and its Captain.
type backgroundCrew struct {
	*testing.T
	eng     *Engine
	id      string
	captain string
	dir     string
	cues    int
}

func newBackgroundCrew(t *testing.T, change func(*Engine)) *backgroundCrew {
	t.Helper()
	ctx := context.Background()
	c := &backgroundCrew{T: t, dir: t.TempDir()}
	claude := provider.NewClaudeAdapter(provider.ClaudeConfig{
		BinaryPath: os.Args[0], ExtraArgs: []string{"-test.run=^TestFakeClaudeCLI$", "--"}, ProbeTimeout: 3 * time.Second,
		Env: map[string]string{"NOVA_FAKE_CLAUDE": "1", "NOVA_FAKE_CLAUDE_SCENARIO": "background", "NOVA_FAKE_CLAUDE_CUES": c.dir, "CLAUDE_CONFIG_DIR": t.TempDir()},
	})
	mock := provider.NewMockAdapter()
	eng, err := NewEngine(Config{Store: openTestStore(t), Registry: provider.NewRegistry(claude, mock), EffectPollInterval: 10 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(eng)
	}
	c.eng = eng
	eng.EnableCaptainReactor().SetCoalesceWindow(time.Millisecond)
	eng.StartEffectWorkers(ctx)
	t.Cleanup(func() { _ = eng.Shutdown(context.Background()) })
	captain, err := eng.store.CreateThread(ctx, protocol.ThreadCreateParams{Kind: protocol.ThreadKindCaptain, Title: "Captain", ProviderID: provider.MockDriverID, ModelID: "mock-model"})
	if err != nil {
		t.Fatal(err)
	}
	th, err := eng.store.CreateThread(ctx, protocol.ThreadCreateParams{Title: "Crew", CaptainID: captain.ID, ProviderID: provider.ClaudeDriverID, ModelID: "claude-sonnet-4-6"})
	if err != nil {
		t.Fatal(err)
	}
	c.id, c.captain = th.ID, captain.ID
	return c
}

func (c *backgroundCrew) cue(what string) {
	c.Helper()
	tmp := filepath.Join(c.dir, "next")
	if err := os.WriteFile(tmp, []byte(what), 0o600); err != nil {
		c.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(c.dir, strconv.Itoa(c.cues))); err != nil {
		c.Fatal(err)
	}
	c.cues++
}

func (c *backgroundCrew) send(text string) string {
	c.Helper()
	res, err := c.eng.SendMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: c.id, Text: text})
	if err != nil || res.Run == nil {
		c.Fatalf("SendMessage(%q) = (%+v, %v), want a run at once", text, res, err)
	}
	return res.Run.ID
}

func (c *backgroundCrew) thread() protocol.Thread {
	c.Helper()
	th, err := c.eng.store.GetThread(context.Background(), c.id)
	if err != nil {
		c.Fatal(err)
	}
	return th
}

func (c *backgroundCrew) run(id string) protocol.Run {
	c.Helper()
	run, err := c.eng.store.GetRun(context.Background(), id)
	if err != nil {
		c.Fatal(err)
	}
	return run
}

// reports are the crew completions the Captain got.
func (c *backgroundCrew) reports() (out []CrewCompletionSummary) {
	c.Helper()
	items, err := c.eng.store.ListTurnItems(context.Background(), c.captain, "")
	if err != nil {
		c.Fatal(err)
	}
	for _, it := range items {
		var in agentNotificationInput
		if it.Kind == TurnItemKindNotification && json.Unmarshal([]byte(it.InputSummary), &in) == nil {
			out = append(out, in.Reports...)
		}
	}
	return out
}

func (c *backgroundCrew) awaitReports(n int) []CrewCompletionSummary {
	c.Helper()
	waitUntil(c.T, 10*time.Second, func() bool { return len(c.reports()) >= n }, "the Captain got no report")
	got := c.reports()
	if len(got) != n {
		c.Fatalf("the Captain got %d reports, want %d: %+v", len(got), n, got)
	}
	return got
}

// awaitTurnEnd waits until the thread's turn has ended.
func (c *backgroundCrew) awaitTurnEnd(runID string) {
	c.Helper()
	waitUntil(c.T, 10*time.Second, func() bool {
		s := c.run(runID).Status
		return s != protocol.RunStatusStarting && s != protocol.RunStatusRunning
	}, "the turn did not end")
}

// A crew thread that ends its turn to wait for work in the background isn't
// done. Its Captain hears of it once, when the turn after that work has ended.
func TestBackgroundWorkHoldsTheCompletion(t *testing.T) {
	for _, work := range []string{"suite", "helper"} {
		t.Run(work, func(t *testing.T) {
			c := newBackgroundCrew(t, nil)
			runID := c.send("start " + work)
			c.awaitTurnEnd(runID)
			if s := c.run(runID).Status; s != protocol.RunStatusWaiting {
				t.Fatalf("the run is %q while the %s still runs, want waiting", s, work)
			}
			waitUntil(t, 5*time.Second, func() bool { return c.thread().Status == "background" }, "the thread is not in the background")
			if got := c.reports(); len(got) > 0 {
				t.Fatalf("the Captain was told while the %s still runs: %+v", work, got)
			}
			c.cue("finish " + work)
			got := c.awaitReports(1)[0]
			if got.RunID != runID || got.Status != "completed" {
				t.Errorf("report = %+v, want run %s completed", got, runID)
			}
			if !strings.Contains(got.Summary, "Waiting for the "+work) || !strings.Contains(got.Summary, "The "+work+" is done.") {
				t.Errorf("summary = %q, want what the whole run said", got.Summary)
			}
			if th := c.thread(); th.Status != protocol.ThreadStatusIdle || c.run(runID).Status != protocol.RunStatusCompleted {
				t.Errorf("thread is %q and its run %q, want idle and completed", th.Status, c.run(runID).Status)
			}
		})
	}
}

func (c *backgroundCrew) awaitStatus(want protocol.ThreadStatus) {
	c.Helper()
	waitUntil(c.T, 10*time.Second, func() bool { return c.thread().Status == want }, "the thread did not get "+string(want))
}

// awaitNoActivity waits for the turn that a report starts in the Captain, after
// which nothing may count as active.
func (c *backgroundCrew) awaitNoActivity() {
	c.Helper()
	waitUntil(c.T, 10*time.Second, func() bool { return c.eng.ActiveRunCount() == 0 }, "something still counts as active")
}

// A message to a waiting thread starts a turn at once, whoever sends it. The
// work goes on, and the Captain hears of both runs once, at the end.
func TestBackgroundThreadTakesMessages(t *testing.T) {
	for _, from := range []string{"user", "agent", "queue"} {
		t.Run(from, func(t *testing.T) {
			c := newBackgroundCrew(t, nil)
			first := c.send("start suite")
			c.awaitTurnEnd(first)
			c.awaitStatus(protocol.ThreadStatusBackground)
			var second string
			if from == "user" {
				second = c.send("How is it going?")
			} else {
				p := AgentNotificationParams{TargetThreadID: c.id, FromThreadID: c.captain, State: "working", Summary: "How is it going?"}
				if from == "agent" {
					p.Delivery = "auto"
				}
				res, err := c.eng.DeliverAgentNotification(context.Background(), p)
				if err != nil || res.Result.Run == nil {
					t.Fatalf("DeliverAgentNotification = (%+v, %v), want a run at once", res.Result, err)
				}
				second = res.Result.Run.ID
			}
			c.awaitTurnEnd(second)
			c.awaitStatus(protocol.ThreadStatusBackground)
			if a, b := c.run(first).Status, c.run(second).Status; a != protocol.RunStatusCompleted || b != protocol.RunStatusWaiting {
				t.Errorf("runs are %q and %q, want completed and waiting", a, b)
			}
			if got := c.reports(); len(got) > 0 {
				t.Fatalf("the Captain was told while the suite still runs: %+v", got)
			}
			c.cue("finish suite")
			got := c.awaitReports(1)[0]
			if got.RunID != second {
				t.Errorf("report = %+v, want run %s", got, second)
			}
			for _, said := range []string{"Waiting for the suite.", "Answered.", "The suite is done."} {
				if !strings.Contains(got.Summary, said) {
					t.Errorf("summary = %q, want it to have %q", got.Summary, said)
				}
			}
		})
	}
}

// A message is accepted, and before its turn is sent, Claude goes on by itself.
// The message keeps the thread, and one report has what both turns said.
func TestMessageMeetsTheTurnAfterBackgroundWork(t *testing.T) {
	c, ctx := newBackgroundCrew(t, nil), context.Background()
	first := c.send("start suite")
	c.awaitTurnEnd(first)
	c.awaitStatus(protocol.ThreadStatusBackground)
	// As SendMessage commits it.
	second, err := c.eng.createFollowUpRun(ctx, c.eng.session(c.id), protocol.RunByUser)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.eng.store.UpdateThreadRuntimeState(ctx, c.id, protocol.ThreadStatusWorking, second.ID, false); err != nil {
		t.Fatal(err)
	}
	c.cue("begin suite")
	waitUntil(t, 10*time.Second, func() bool { return c.run(first).Status == protocol.RunStatusRunning }, "Claude didn't go on")
	th := c.thread()
	if err := c.eng.runProviderTurnStart(ctx, turnStartEffectPayload{ThreadID: c.id, RunID: second.ID, RunOrdinal: second.Ordinal, ProviderID: th.ProviderID, ModelID: th.ModelID, Effort: string(th.Effort), Speed: string(th.Speed), Permission: string(th.PermissionMode), Text: "Hello"}); err != nil {
		t.Fatal(err)
	}
	got := c.awaitReports(1)[0]
	if got.RunID != second.ID || got.Status != "completed" || !strings.Contains(got.Summary, "The suite is done.") || !strings.Contains(got.Summary, "Answered.") {
		t.Errorf("report = %+v, want run %s with both turns", got, second.ID)
	}
	c.awaitNoActivity()
	if a, th := c.run(first).Status, c.thread(); a != protocol.RunStatusCompleted || th.Status != protocol.ThreadStatusIdle || len(c.reports()) != 1 {
		t.Errorf("the first run is %q, the thread %q, and the Captain has %d reports", a, th.Status, len(c.reports()))
	}
}

// A steer that the turn left unanswered doesn't end the wait for the work.
func TestUnansweredSteerWhileBackgroundWorkRuns(t *testing.T) {
	c := newBackgroundCrew(t, func(e *Engine) { e.followUpWindow = 300 * time.Millisecond })
	first := c.send("start suite and stay")
	waitUntil(t, 10*time.Second, func() bool { return c.eng.stillRunning(c.id) != "" }, "the suite didn't start")
	if res, err := c.eng.SendMessage(context.Background(), "", protocol.MessageSendParams{ThreadID: c.id, Text: "Hurry"}); err != nil || res.Run != nil || res.Queued != nil {
		t.Fatalf("SendMessage = (%+v, %v), want a steer", res, err)
	}
	c.awaitTurnEnd(first)
	c.awaitStatus(protocol.ThreadStatusBackground)
	waitUntil(t, 10*time.Second, func() bool { return !c.eng.followUpPending(c.id) }, "the steer is still awaited")
	if got := c.reports(); len(got) > 0 || c.thread().Status != protocol.ThreadStatusBackground {
		t.Fatalf("while the suite runs the thread is %q and the Captain has %+v", c.thread().Status, got)
	}
	c.cue("finish suite")
	if got := c.awaitReports(1)[0]; got.RunID != first || !strings.Contains(got.Summary, "The suite is done.") {
		t.Errorf("report = %+v, want run %s with the end of the suite", got, first)
	}
}

// Work left by a stop is over: no later turn waits for what comes of it.
func TestWorkLeftByAStopWakesNobody(t *testing.T) {
	now := time.Now()
	as := &activeSession{stoppedAt: now, work: []provider.BackgroundWork{{Name: "old", Started: now.Add(-time.Minute)}, {Name: "server", Started: now.Add(time.Minute), Endless: true}}}
	e := &Engine{}
	if e.backgroundWorkChanged(as, nil); !as.wakeBy.IsZero() {
		t.Error("the end of old work is awaited")
	}
	as.work = []provider.BackgroundWork{{Name: "new", Started: now.Add(time.Minute)}}
	if e.backgroundWorkChanged(as, nil); as.wakeBy.IsZero() {
		t.Error("the end of new work isn't awaited")
	}
}

// What was queued while the turn ran is sent when the turn ends.
func TestBackgroundWorkDoesNotHoldTheQueue(t *testing.T) {
	c := newBackgroundCrew(t, nil)
	var once sync.Once
	c.eng.beforeHold = func() {
		once.Do(func() {
			_, err := c.eng.store.EnqueueMessage(context.Background(), protocol.QueuedMessage{ThreadID: c.id, Text: "And then?", Mode: "queue"})
			if err != nil {
				t.Error(err)
			}
		})
	}
	first := c.send("start suite")
	waitUntil(t, 10*time.Second, func() bool {
		runs, err := c.eng.store.ListRuns(context.Background(), c.id)
		return err == nil && len(runs) == 2 && c.run(first).Status == protocol.RunStatusCompleted
	}, "the queued message waited for the suite")
}

// After a stop, the command that still runs holds neither that run nor a later
// one, and doesn't count as activity. A stopped run isn't reported.
func TestStopWhileBackgroundWorkRuns(t *testing.T) {
	c := newBackgroundCrew(t, nil)
	first := c.send("start suite")
	c.awaitTurnEnd(first)
	c.awaitStatus(protocol.ThreadStatusBackground)
	if n := c.eng.ActiveRunCount(); n != 1 {
		t.Errorf("%d active runs while the thread waits, want 1", n)
	}
	if err := c.eng.StopThread(context.Background(), "", protocol.ThreadStopParams{ThreadID: c.id}); err != nil {
		t.Fatal(err)
	}
	if s, th := c.run(first).Status, c.thread(); s != protocol.RunStatusInterrupted || th.Status != protocol.ThreadStatusIdle {
		t.Errorf("after the stop, the run is %q and the thread %q, want interrupted and idle", s, th.Status)
	}
	if n := c.eng.ActiveRunCount(); n != 0 {
		t.Errorf("%d active runs after the stop, want 0", n)
	}
	second := c.send("hello")
	c.awaitTurnEnd(second)
	got := c.awaitReports(1)[0]
	if got.RunID != second || c.run(second).Status != protocol.RunStatusCompleted {
		t.Errorf("report = %+v, run %q; the old command holds the new run", got, c.run(second).Status)
	}
	c.awaitNoActivity()
	if !strings.Contains(got.Summary, "Still running in the background: full suite") {
		t.Errorf("summary = %q, want it to name the suite", got.Summary)
	}
}

// A stop that comes just before the run is held ends it before it returns.
func TestStopWhileTheRunIsBeingHeld(t *testing.T) {
	c := newBackgroundCrew(t, nil)
	reached := make(chan struct{})
	c.eng.beforeHold = func() {
		close(reached)
		as := c.eng.session(c.id)
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
			as.mu.Lock()
			stopped := !as.stoppedAt.IsZero()
			as.mu.Unlock()
			if stopped {
				return
			}
		}
		t.Error("the stop did not come")
	}
	run := c.send("start suite")
	<-reached
	if s, n := c.thread().Status, c.eng.ActiveRunCount(); s != protocol.ThreadStatusBackground || n != 1 {
		t.Errorf("before the stop, the thread is %q with %d active runs, want background and 1", s, n)
	}
	if err := c.eng.StopThread(context.Background(), "", protocol.ThreadStopParams{ThreadID: c.id}); err != nil {
		t.Fatal(err)
	}
	if s, th, n := c.run(run).Status, c.thread().Status, c.eng.ActiveRunCount(); s != protocol.RunStatusInterrupted || th != protocol.ThreadStatusIdle || n != 0 {
		t.Errorf("after the stop, the run is %q, the thread %q and %d runs are active; want interrupted, idle and 0", s, th, n)
	}
}

// Nor does a thread wait after a stop that comes while the work ends or while
// the agent goes on after it.
func TestStopWhileBackgroundWorkEnds(t *testing.T) {
	for _, cue := range []string{"finish suite", "drop suite"} {
		t.Run(cue, func(t *testing.T) {
			c := newBackgroundCrew(t, func(e *Engine) { e.followUpWindow = time.Millisecond })
			run := c.send("start suite")
			c.awaitStatus(protocol.ThreadStatusBackground)
			c.cue(cue)
			as := c.eng.session(c.id)
			waitUntil(t, 5*time.Second, func() bool {
				as.mu.Lock()
				defer as.mu.Unlock()
				return len(as.work) == 0
			}, "the work did not end")
			if err := c.eng.StopThread(context.Background(), "", protocol.ThreadStopParams{ThreadID: c.id}); err != nil {
				t.Fatal(err)
			}
			if s, th := c.run(run).Status, c.thread().Status; s == protocol.RunStatusWaiting || th == protocol.ThreadStatusBackground {
				t.Errorf("after the stop, the run is %q and the thread %q", s, th)
			}
			c.awaitNoActivity()
		})
	}
}

// Nor is a run held once the agent's process has ended.
func TestNoRunIsHeldForAnEndedAgent(t *testing.T) {
	c := newBackgroundCrew(t, nil)
	run := c.send("start suite")
	c.awaitStatus(protocol.ThreadStatusBackground)
	as := c.eng.session(c.id)
	var w *waitingRun
	waitUntil(t, 5*time.Second, func() bool {
		as.mu.Lock()
		defer as.mu.Unlock()
		w = takeWaitLocked(as)
		as.closed = w != nil
		return w != nil
	}, "the run is not held")
	c.eng.holdRun(as, w)
	if s, n := c.run(run).Status, c.eng.ActiveRunCount(); s != protocol.RunStatusFailed || n != 0 {
		t.Errorf("the run is %q with %d active, want failed and 0", s, n)
	}
}

// A turn that ended before the stop reached the agent doesn't hold its run,
// whatever its work does.
func TestTurnEndsAsItIsStopped(t *testing.T) {
	c := newBackgroundCrew(t, nil)
	run := c.send("start suite and stay")
	var as *activeSession
	waitUntil(t, 5*time.Second, func() bool {
		if as = c.eng.session(c.id); as == nil {
			return false
		}
		as.mu.Lock()
		defer as.mu.Unlock()
		return len(as.work) == 1
	}, "the suite did not start")
	c.eng.backgroundWorkChanged(as, nil)
	c.eng.stopWait(as)
	c.eng.backgroundWorkChanged(as, []provider.BackgroundWork{{Name: "started just before the stop", Started: time.Now()}})
	c.eng.settleTurnTerminal(context.Background(), as, "settled", "", nil)
	if s, th := c.run(run).Status, c.thread().Status; s != protocol.RunStatusCompleted || th != protocol.ThreadStatusIdle {
		t.Errorf("the run is %q and the thread %q, want completed and idle", s, th)
	}
	as.mu.Lock()
	defer as.mu.Unlock()
	if left := c.eng.workLeftLocked(as); left > 0 {
		t.Errorf("that work can hold a later run for %v", left)
	}
}

// Work that may never end holds the run up to a limit, and a server not at all.
func TestBackgroundWorkThatNeverEnds(t *testing.T) {
	for work, name := range map[string]string{"server": "dev server", "suite": "full suite"} {
		t.Run(work, func(t *testing.T) {
			c := newBackgroundCrew(t, func(e *Engine) {
				if work == "suite" {
					e.workLimit, e.followUpWindow = 300*time.Millisecond, 10*time.Millisecond
				}
			})
			run := c.send("start " + work)
			if got := c.awaitReports(1)[0]; got.RunID != run || got.Status != "completed" || !strings.Contains(got.Summary, "Still running in the background: "+name) {
				t.Errorf("report = %+v, want it completed and to name the %s", got, name)
			}
			c.awaitNoActivity()
			if s := c.thread().Status; s != protocol.ThreadStatusIdle {
				t.Errorf("the thread is %q afterwards, want idle", s)
			}
		})
	}
}

// A thread doesn't wait for good for an agent that doesn't come back.
func TestBackgroundWorkIsLost(t *testing.T) {
	t.Run("ended without a turn", func(t *testing.T) {
		c := newBackgroundCrew(t, func(e *Engine) { e.followUpWindow = 50 * time.Millisecond })
		run := c.send("start helper")
		c.awaitTurnEnd(run)
		c.cue("drop helper")
		if got := c.awaitReports(1)[0]; got.RunID != run || got.Status != "completed" {
			t.Errorf("report = %+v, want run %s completed", got, run)
		}
	})
	t.Run("the agent's process ended", func(t *testing.T) {
		c := newBackgroundCrew(t, nil)
		run := c.send("start helper")
		c.awaitTurnEnd(run)
		c.awaitStatus(protocol.ThreadStatusBackground)
		c.cue("exit")
		if got := c.awaitReports(1)[0]; got.RunID != run || got.Status != "failed" || !strings.Contains(got.Error, "process ended") {
			t.Errorf("report = %+v, want run %s failed", got, run)
		}
	})
	t.Run("the daemon started again", func(t *testing.T) {
		c := newBackgroundCrew(t, nil)
		run := c.send("start helper")
		c.awaitTurnEnd(run)
		c.awaitStatus(protocol.ThreadStatusBackground)
		if err := c.eng.Shutdown(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := c.eng.RecoverOnBoot(context.Background()); err != nil {
			t.Fatal(err)
		}
		if s, th := c.run(run).Status, c.thread(); s != protocol.RunStatusAborted || th.Status != protocol.ThreadStatusIdle {
			t.Errorf("the run is %q and the thread %q, want aborted and idle", s, th.Status)
		}
	})
}

// A report removes the runs that it was about, not one that was handed over
// while it was sent.
func TestReportKeepsRunsCarriedMeanwhile(t *testing.T) {
	e := &Engine{}
	e.carryRun("t", "told")
	e.AddOnThreadRunEnd(func(string, string, protocol.RunStatus, string) { e.carryRun("t", "new") })
	e.notifyThreadRunEnd("t", "run", protocol.RunStatusCompleted, "")
	if got := e.carriedBy("t"); len(got) != 1 || got[0] != "new" {
		t.Errorf("carried = %v, want only the new one", got)
	}
}

func TestStopOneBackgroundTask(t *testing.T) {
	c := newBackgroundCrew(t, nil)
	run := c.send("start suite and start server")
	c.awaitStatus(protocol.ThreadStatusBackground)
	work := func() []protocol.BackgroundTask { return liveFacts(c.eng, c.id).Background }
	stops := func() string {
		raw, _ := os.ReadFile(filepath.Join(c.dir, "stops"))
		return string(raw)
	}
	var server, suite string
	for _, w := range work() {
		switch w.Name {
		case "dev server":
			server = w.StopID
		case "full suite":
			suite = w.StopID
		}
	}
	if server == "" || suite == "" || server == suite {
		t.Fatalf("want two stoppable tasks, got %+v", work())
	}
	stop := func() {
		t.Helper()
		if err := c.eng.StopBackground(t.Context(), protocol.ThreadStopBackgroundParams{ThreadID: c.id, StopID: server}); err != nil {
			t.Fatal(err)
		}
	}
	stop()
	if stops() != "server\n" || len(work()) != 2 {
		t.Fatalf("before confirmation, stops %q, work %+v", stops(), work())
	}
	c.cue("drop server")
	waitUntil(t, 5*time.Second, func() bool { return len(work()) == 1 }, "stopped server still listed")
	stop() // Another click was on its way when the server finished.
	if stops() != "server\n" || work()[0].StopID != suite || c.run(run).Status != protocol.RunStatusWaiting {
		t.Fatalf("stale stop affected the suite: stops %q, work %+v, run %s", stops(), work(), c.run(run).Status)
	}
	c.cue("finish suite")
	c.awaitStatus(protocol.ThreadStatusIdle)
}

func TestBackgroundStopRefused(t *testing.T) {
	c := newBackgroundCrew(t, nil)
	c.send("start helper")
	c.awaitStatus(protocol.ThreadStatusBackground)
	w := liveFacts(c.eng, c.id).Background[0]
	err := c.eng.StopBackground(t.Context(), protocol.ThreadStopBackgroundParams{ThreadID: c.id, StopID: w.StopID})
	if err == nil || !strings.Contains(err.Error(), "helper refused") {
		t.Fatalf("got %v, want the agent's failure", err)
	}
	if left := liveFacts(c.eng, c.id).Background; len(left) != 1 || left[0] != w || c.thread().Status != protocol.ThreadStatusBackground {
		t.Fatalf("refusal changed the work: %+v", left)
	}
}

func TestGroupStopRequestsEveryBackgroundTask(t *testing.T) {
	c := newBackgroundCrew(t, nil)
	c.send("start server and start suite")
	c.awaitStatus(protocol.ThreadStatusBackground)
	if err := c.eng.StopThread(t.Context(), "", protocol.ThreadStopParams{ThreadID: c.id}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(c.dir, "stops"))
	if string(raw) != "server\nsuite\n" && string(raw) != "suite\nserver\n" {
		t.Errorf("group stop sent %q", raw)
	}
	c.awaitStatus(protocol.ThreadStatusIdle)
}

func TestGroupStopStillInterruptsClaude(t *testing.T) {
	for _, legacy := range []bool{true, false} {
		t.Run(map[bool]string{true: "legacy", false: "refused"}[legacy], func(t *testing.T) {
			c := newBackgroundCrew(t, nil)
			if legacy {
				if err := os.WriteFile(filepath.Join(c.dir, "legacy"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			c.send("start helper")
			c.awaitStatus(protocol.ThreadStatusBackground)
			work := liveFacts(c.eng, c.id).Background
			if len(work) != 1 || (work[0].StopID == "") != legacy {
				t.Fatalf("unexpected availability of row Stop: %+v", work)
			}
			err := c.eng.StopThread(t.Context(), "", protocol.ThreadStopParams{ThreadID: c.id})
			if legacy && err != nil || !legacy && (err == nil || !strings.Contains(err.Error(), "helper refused")) {
				t.Fatalf("group stop error = %v, legacy = %t", err, legacy)
			}
			waitUntil(t, 5*time.Second, func() bool {
				_, err := os.Stat(filepath.Join(c.dir, "interrupted"))
				return err == nil
			}, "group Stop did not interrupt")
			c.awaitStatus(protocol.ThreadStatusIdle)
		})
	}
}

// Codex can refuse clean after the turn ended, or acknowledge it before
// the terminals actually disappear from its list.
func TestGroupStopIdleCodexTerminals(t *testing.T) {
	f := newFakeCodex(t, "0", ":")
	ended := filepath.Join(f.dir, "ended")
	testscript.Write(t, filepath.Join(f.dir, "codex"), `#!/bin/sh
while read -r line; do
  id=$(printf '%s' "$line" | sed 's/.*"id":\([0-9]*\).*/\1/')
  case "$line" in
  *'"method":"thread/start"'*) echo '{"id":'$id',"result":{"thread":{"id":"th-1"}}}' ;;
  *'"method":"turn/start"'*)
    echo '{"id":'$id',"result":{"turn":{"id":"tu-1"}}}'
    echo '{"method":"turn/completed","params":{"threadId":"th-1","turn":{"id":"tu-1","status":"completed"}}}' ;;
  *'"method":"thread/backgroundTerminals/list"'*)
    data='[{"processId":"1","itemId":"a","command":"serve"},{"processId":"2","itemId":"b","command":"build"}]'
    if [ -e "`+ended+`" ]; then data='[]'; fi
    echo '{"id":'$id',"result":{"data":'$data'}}' ;;
  *'"method":"thread/backgroundTerminals/clean"'*'"threadId":"th-1"'*)
    if [ -z "$tried" ]; then
      tried=yes
      echo '{"id":'$id',"error":{"code":-32000,"message":"clean refused"}}'
    else
      echo '{"id":'$id',"result":{}}'
    fi ;;
  *'"id":'*) echo '{"id":'$id',"result":{}}' ;;
  esac
done
`)
	f.send()
	f.ended()
	work := func() []protocol.BackgroundTask { return liveFacts(f.eng, f.thread.ID).Background }
	waitUntil(t, 5*time.Second, func() bool { return len(work()) == 2 }, "the terminals never appeared")
	before := work()
	stop := func() error {
		return f.eng.StopThread(t.Context(), "", protocol.ThreadStopParams{ThreadID: f.thread.ID})
	}
	if err := stop(); err == nil || !strings.Contains(err.Error(), "clean refused") {
		t.Fatalf("first group stop = %v, want Codex's refusal", err)
	}
	if !slices.Equal(work(), before) {
		t.Fatalf("refusal changed the terminals: %+v", work())
	}
	if err := stop(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(work(), before) {
		t.Fatalf("acknowledgment removed live terminals: %+v", work())
	}
	if err := os.WriteFile(ended, nil, 0600); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, 5*time.Second, func() bool { return len(work()) == 0 }, "ended terminals still listed")
}
