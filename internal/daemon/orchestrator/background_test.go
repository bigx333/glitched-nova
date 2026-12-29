package orchestrator

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"glitched-nova/internal/daemon/provider"
	"glitched-nova/internal/protocol"
)

// runFakeClaudeBackground mimics CLI 2.1.358 with background work. A message
// "start suite", "start helper" or "start server" starts that work and ends the
// turn. The test then gives cues as files in dir, named 0, 1 and so on:
// "finish X" ends the work and has the CLI begin a turn of its own, "drop X"
// ends it without one, and "exit" ends the process.
func runFakeClaudeBackground(dir string) {
	var mu sync.Mutex
	out := json.NewEncoder(os.Stdout)
	write := func(frames ...map[string]any) {
		mu.Lock()
		defer mu.Unlock()
		for _, f := range frames {
			_ = out.Encode(f)
		}
	}
	type frame = map[string]any
	system := func(subtype string, f frame) frame {
		f["type"], f["subtype"], f["session_id"] = "system", subtype, "fake_sess"
		return f
	}
	initFrame := func() frame { return system("init", frame{"model": "claude-sonnet-4-6", "cwd": "."}) }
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
			switch what {
			case "finish":
				write(append(end(id, "completed"), initFrame(), text("The "+id+" is done."), result)...)
			case "drop":
				write(end(id, "stopped")...)
			case "exit":
				os.Exit(0)
			}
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
			} `json:"request"`
		}
		if json.Unmarshal(in.Bytes(), &msg) != nil {
			continue
		}
		switch msg.Type {
		case "control_request":
			if msg.Request.Subtype == "interrupt" { // It ends helpers, not commands.
				write(end("helper", "killed")...)
			}
			write(frame{"type": "control_response", "response": frame{"subtype": "success", "request_id": msg.RequestID, "response": frame{}}})
		case "user":
			write(lifecycle(msg.UUID, "queued"), lifecycle(msg.UUID, "started"), initFrame())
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
			write(text(reply), result, lifecycle(msg.UUID, "completed"))
		}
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
